package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"

	"github.com/et8x8/melon/internal/launch"
	"github.com/et8x8/melon/internal/state"
)

// CommandRequest は command ステップの実行要求。
type CommandRequest struct {
	Cmd string
	// Argv を指定するとシェルを介さずこの argv で実行する（サンドボックス経由の実行など）。
	Argv []string
	// ReplaceEnv なら Env だけを環境変数として渡す（親プロセスの環境変数を引き継がない）。
	ReplaceEnv bool
	Cwd        string
	Env        map[string]string
	Timeout    time.Duration
	// Abort が閉じたら、コマンドを止める（並列のほかの分岐で実行全体が中止されたとき）。
	Abort <-chan struct{}
}

// CommandOutcome は command ステップの実行結果。
type CommandOutcome struct {
	ExitCode int
	Stdout   string
	Stderr   string
	TimedOut bool
	// Lingering は、コマンドの終了後も同じプロセスグループのプロセスを止められなかったこと。
	Lingering bool
}

// CommandRunner は command ステップを実行する。
type CommandRunner interface {
	Run(req CommandRequest) CommandOutcome
}

// OutputLimit は状態ファイルへ残す出力の上限（末尾を残す）。
const OutputLimit = 64 * 1024

// Tail は文字列の末尾 limit バイトを残す。
func Tail(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	return fmt.Sprintf("…（先頭 %d バイトを省略）\n", len(s)-limit) + s[len(s)-limit:]
}

// tailBuffer は末尾だけを保持する書き込み先。
type tailBuffer struct {
	mu    sync.Mutex
	buf   []byte
	total int
	limit int
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.total += len(p)
	t.buf = append(t.buf, p...)
	if len(t.buf) > t.limit*2 {
		t.buf = append([]byte(nil), t.buf[len(t.buf)-t.limit:]...)
	}
	return len(p), nil
}

func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	s := string(bytes.ToValidUTF8(t.buf, []byte("�")))
	if len(t.buf) > t.limit || t.total > len(t.buf) {
		return Tail(s, t.limit)
	}
	return s
}

// groups は実行中のコマンドのプロセスグループ。shuttingDown が立ったら新しいコマンドを起動しない（中断時）。
var (
	groupsMu     sync.Mutex
	groups       = map[int]bool{}
	shuttingDown bool
)

func groupGone(g int) bool { return errors.Is(syscall.Kill(-g, 0), syscall.ESRCH) }

// stopGroup はプロセスグループを止め（SIGTERM、2 秒後に SIGKILL）、消えたことを確かめられたら true を返す。
func stopGroup(g int, term bool) bool {
	if term {
		_ = syscall.Kill(-g, syscall.SIGTERM)
		for i := 0; i < 40 && !groupGone(g); i++ {
			time.Sleep(50 * time.Millisecond)
		}
	}
	if !groupGone(g) {
		_ = syscall.Kill(-g, syscall.SIGKILL)
	}
	for i := 0; i < 40 && !groupGone(g); i++ {
		time.Sleep(50 * time.Millisecond)
	}
	return groupGone(g)
}

// AcceptCommands はコマンドの起動の締め切りを解除する（実行の開始時に呼ぶ）。
func AcceptCommands() {
	groupsMu.Lock()
	shuttingDown = false
	groupsMu.Unlock()
}

// StopRunningCommands は新しいコマンドの起動を締め切り、実行中のすべてのコマンドのプロセスグループを止める。
// すべて終了したことを確かめられたら true を返す。中断（SIGINT・SIGTERM）で終了する前に呼ぶ。
func StopRunningCommands() bool {
	groupsMu.Lock()
	shuttingDown = true
	var list []int
	for g := range groups {
		list = append(list, g)
	}
	groupsMu.Unlock()
	ok := true
	for _, g := range list {
		if !stopGroup(g, true) {
			ok = false
		}
	}
	return ok
}

// ShellRunner は /bin/sh -c でコマンドを実行する（macOS / Linux 共通）。タイムアウト時はプロセスグループごと止める。
type ShellRunner struct{}

// Run はコマンドを実行する。
func (ShellRunner) Run(req CommandRequest) CommandOutcome {
	argv := req.Argv
	if len(argv) == 0 {
		argv = []string{"/bin/sh", "-c", req.Cmd}
	}
	ctx, cancel := context.WithTimeout(context.Background(), req.Timeout)
	defer cancel()
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = req.Cwd
	var env []string
	if !req.ReplaceEnv {
		env = os.Environ()
	}
	for k, v := range req.Env {
		env = append(env, k+"="+v)
	}
	cmd.Env = env
	cmd.Stdin = nil
	stdout := &tailBuffer{limit: OutputLimit}
	stderr := &tailBuffer{limit: OutputLimit}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// 起動と登録は、中断時の締め切りと排他にする（締め切った後は起動しない）
	groupsMu.Lock()
	aborted := false
	select {
	case <-req.Abort:
		aborted = true
	default:
	}
	if shuttingDown || aborted {
		groupsMu.Unlock()
		return CommandOutcome{ExitCode: 130, Stderr: "（中断・中止のため、コマンドを起動しませんでした）"}
	}
	if err := cmd.Start(); err != nil {
		groupsMu.Unlock()
		return CommandOutcome{ExitCode: 127, Stderr: err.Error()}
	}
	pgid := cmd.Process.Pid
	groups[pgid] = true
	groupsMu.Unlock()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	timedOut := false
	var err error
	select {
	case err = <-done:
	case <-req.Abort:
		aborted = true
	case <-ctx.Done():
		timedOut = true
	}
	if timedOut || aborted {
		_ = syscall.Kill(-pgid, syscall.SIGTERM)
		select {
		case err = <-done:
		case <-time.After(2 * time.Second):
			_ = syscall.Kill(-pgid, syscall.SIGKILL)
			err = <-done
		}
	}
	out := CommandOutcome{Stdout: stdout.String(), Stderr: stderr.String(), TimedOut: timedOut}
	// コマンドが終わった後も、同じプロセスグループに残ったプロセス（バックグラウンドで起動したものなど）を止めて、消えたことを確かめる。
	// 1 回の確認の結果で、登録の解除と結果を決める（確かめられなければ登録を残し、中断時にもう一度止める）
	if stopGroup(pgid, false) {
		groupsMu.Lock()
		delete(groups, pgid)
		groupsMu.Unlock()
	} else {
		out.Lingering = true
	}
	var ee *exec.ExitError
	switch {
	case aborted:
		out.ExitCode = 130
		out.Stderr += "\n（実行全体が中止されたため、コマンドを止めました）"
	case timedOut:
		out.ExitCode = 124
		out.Stderr += fmt.Sprintf("\n（%d 秒でタイムアウトしました）", int(req.Timeout.Seconds()))
	case err == nil:
		out.ExitCode = 0
	case errors.As(err, &ee):
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			out.ExitCode = 128 + int(ws.Signal())
		} else {
			out.ExitCode = ee.ExitCode()
		}
	default:
		out.ExitCode = 1
		out.Stderr += err.Error()
	}
	return out
}

// Question はワーカーからの質問。
type Question struct {
	ID   string
	Text string
}

// WorkerRunRequest はワーカー 1 ターンの実行要求。
type WorkerRunRequest struct {
	Key    string
	StepID string
	// OutputDir はワーカーが出力ファイル（output.json など）を書くディレクトリ（ワーカーが書き込める）。
	OutputDir string
	// RuntimeDir はランタイムだけが書くディレクトリ（タスク本文・回答ファイルなど）。
	RuntimeDir string
	Plan       *launch.Plan
	// AttachSession は中断前に起動済みだったセッション（再開時に完了待ちへ再接続する）。
	AttachSession *state.WorkerSession
	Timeout       time.Duration
	// OnStarted は起動直後に呼ばれる（セッションを状態ファイルへ記録するため）。
	OnStarted func(s *state.WorkerSession)
	// OnQuestion はワーカーからの質問を人間へ取り次ぎ、回答を返す。
	OnQuestion func(q Question) (string, error)
	// Aborted は実行全体が中止されていれば、その理由を返す。
	Aborted func() error
}

// WorkerOutcome はワーカー 1 ターンの結果。
type WorkerOutcome struct {
	Status     string // success | failure
	Session    *state.WorkerSession
	Summary    string
	HasSummary bool
	// Unavailable はエージェントが利用できなかった理由（設定されていれば次の候補へ切り替える）。
	Unavailable string
	// Escalation はワーカーが送った権限追加の要求の本文（設定されていれば承認待ちで一時停止する）。
	Escalation *string
}

// WorkerExecutor はワーカーを実行する。メソッドは状態のロックを持たずに呼ぶ。
type WorkerExecutor interface {
	Run(req WorkerRunRequest) (WorkerOutcome, error)
	// Release はセッションを終わらせ、ランタイムが作ったターミナルを閉じる。止まったことを確かめられたら true。
	Release(s *state.WorkerSession) bool
	// Cleanup は起動の途中で中断して残ったターミナルを閉じる。すべて閉じたことを確かめられたら true。
	Cleanup() bool
}
