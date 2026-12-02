package orca

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/et8x8/melon/internal/config"
	"github.com/et8x8/melon/internal/engine"
	"github.com/et8x8/melon/internal/launch"
	"github.com/et8x8/melon/internal/state"
)

// stopCallTimeout は停止に使う Orca の呼び出し（worker-abandon・terminal list・terminal close）の期限。
const stopCallTimeout = 60 * time.Second

// maxNudges は完了報告なしでターンを終えたワーカーに、完了報告を促す回数の上限。
const maxNudges = 2

// idleCheckRounds は定期的な確認（タスクの状態・止まった画面）を行う受信待ちの回数の間隔。
const idleCheckRounds = 12

// screenTailLines は利用不可の判定に使う画面末尾の行数。
const screenTailLines = 40

var runIDPattern = regexp.MustCompile(`^run_`)
var unsafeIDRE = regexp.MustCompile(`[^A-Za-z0-9_-]`)

// mailbox は Run 単位のメールボックス。1 つの受信ループで読み、dispatch ごとに振り分ける。
// Orca 側を既読にしない（check --all）ので、中断から再開したときも同じメッセージをもう一度読める。
type mailbox struct {
	client   *Client
	runID    string
	wait     time.Duration
	mu       sync.Mutex
	buffer   []Message
	loaded   map[string]bool
	polled   bool
	polling  chan struct{}
	failures int
	pollErr  error
}

func (b *mailbox) take(match func(Message) bool) (Message, bool) {
	for i, m := range b.buffer {
		if match(m) {
			b.buffer = append(b.buffer[:i], b.buffer[i+1:]...)
			return m, true
		}
	}
	return Message{}, false
}

// next は条件に合うメッセージを 1 件取り出す。なければ受信を 1 回行う（並行する呼び出しは同じ受信を待つ）。
func (b *mailbox) next(match func(Message) bool) (Message, bool, error) {
	b.mu.Lock()
	if m, ok := b.take(match); ok {
		b.mu.Unlock()
		return m, true, nil
	}
	ch := b.polling
	if ch == nil {
		ch = make(chan struct{})
		b.polling = ch
		b.mu.Unlock()
		err := b.poll()
		b.mu.Lock()
		b.pollErr = err
		b.polling = nil
		close(ch)
	} else {
		b.mu.Unlock()
		<-ch
		b.mu.Lock()
	}
	defer b.mu.Unlock()
	if b.pollErr != nil {
		return Message{}, false, b.pollErr
	}
	m, ok := b.take(match)
	return m, ok, nil
}

func (b *mailbox) poll() error {
	b.mu.Lock()
	polled := b.polled
	b.polled = true
	b.mu.Unlock()
	// 2 回目以降は間隔を空ける（既読にしないので、待ち合わせではなく一定間隔で読む）
	if polled {
		time.Sleep(b.wait)
	}
	r, _ := b.client.Call([]string{"orchestration", "check", "--run", b.runID, "--all", "--types", "worker_done,escalation,question"},
		CallOptions{Timeout: 60 * time.Second, AllowFailure: true, NoReceipt: true})
	if r == nil || r["ok"] == false {
		// 受信に失敗し続けるときは空回りせず、待ち時間を伸ばして再試行し、続くようなら中止する
		b.mu.Lock()
		b.failures++
		f := b.failures
		b.mu.Unlock()
		if f >= 10 {
			return &Error{Msg: "orchestration check が連続して失敗したため、ワーカーの完了待ちを中止しました"}
		}
		base := b.wait
		if base > time.Second {
			base = time.Second
		}
		d := base * time.Duration(1<<f)
		if d > 30*time.Second {
			d = 30 * time.Second
		}
		time.Sleep(d)
		return nil
	}
	msgs := ExtractMessages(r)
	b.mu.Lock()
	defer b.mu.Unlock()
	b.failures = 0
	// 古いものから振り分ける
	for i := len(msgs) - 1; i >= 0; i-- {
		m := msgs[i]
		if b.loaded[m.ID] {
			continue
		}
		b.loaded[m.ID] = true
		b.buffer = append(b.buffer, m)
	}
	return nil
}

// questionRecord はランタイムだけが書くディレクトリに残す、回答待ちの質問の記録。
type questionRecord struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

func safeID(id string) string { return unsafeIDRE.ReplaceAllString(id, "_") }

func questionFile(dir, id string) string {
	return filepath.Join(dir, "question-"+safeID(id)+".json")
}
func deliveredFile(dir, id string) string {
	return filepath.Join(dir, "delivered-"+safeID(id)+".txt")
}

func exists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

// undeliveredQuestions は受け取ったが回答を届けていない質問（受け取った順）。
func undeliveredQuestions(dir string) []questionRecord {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	type rec struct {
		q  questionRecord
		at time.Time
	}
	var out []rec
	for _, e := range entries {
		n := e.Name()
		if !strings.HasPrefix(n, "question-") || !strings.HasSuffix(n, ".json") {
			continue
		}
		f := filepath.Join(dir, n)
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		var q questionRecord
		if json.Unmarshal(b, &q) != nil || q.ID == "" || exists(deliveredFile(dir, q.ID)) {
			continue
		}
		info, err := os.Stat(f)
		if err != nil {
			continue
		}
		out = append(out, rec{q, info.ModTime()})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].at.Before(out[j].at) })
	qs := make([]questionRecord, len(out))
	for i, r := range out {
		qs[i] = r.q
	}
	return qs
}

// MatchUnavailablePattern は画面の行のどれかに一致した利用不可パターンを返す（不正な正規表現は無視する）。
func MatchUnavailablePattern(lines, patterns []string) string {
	for _, p := range patterns {
		re, err := regexp.Compile("(?i)" + p)
		if err != nil {
			continue
		}
		for _, l := range lines {
			if re.MatchString(l) {
				return p
			}
		}
	}
	return ""
}

// errAbortedLaunch は起動の途中で実行全体が中止されたことを、作ったターミナルの後片付けへ伝える。
type errAbortedLaunch struct{ reason error }

func (e *errAbortedLaunch) Error() string { return e.reason.Error() }

// Executor は Orca の orchestration でワーカーを実行する。
type Executor struct {
	client  *Client
	cfg     *config.Config
	store   *state.Store
	environ []string
	runOnce sync.Mutex
	box     *mailbox
	cleanup sync.Once
	cleanOK bool
}

// NewExecutor は Orca 実行器を作る。
func NewExecutor(cfg *config.Config, store *state.Store, environ []string) *Executor {
	if environ == nil {
		environ = os.Environ()
	}
	return &Executor{client: NewClient(cfg, filepath.Join(store.Dir, "orca-receipts")), cfg: cfg, store: store, environ: environ}
}

// Client は Orca クライアントを返す。
func (x *Executor) Client() *Client { return x.client }

// ensureRun はワークフロー実行ごとに Orca の Run を 1 つ作り、全ワーカーをその配下に置く。
func (x *Executor) ensureRun() (string, error) {
	x.runOnce.Lock()
	defer x.runOnce.Unlock()
	x.store.Mu.Lock()
	id := x.store.State.OrcaRunID
	wf, rid := x.store.State.WorkflowID, x.store.State.RunID
	x.store.Mu.Unlock()
	if id != "" {
		return id, nil
	}
	r, err := x.client.Call([]string{"orchestration", "run-create", "--objective", fmt.Sprintf("workflow %s（実行 %s）", wf, rid)}, CallOptions{})
	if err != nil {
		return "", err
	}
	id = FindString(r, []string{"id", "runId"}, runIDPattern)
	if id == "" {
		id = FindString(r, []string{"runId", "id"}, nil)
	}
	if id == "" {
		return "", &Error{Msg: "orchestration run-create の応答から Run ID を取得できませんでした", Receipt: r}
	}
	x.store.Mu.Lock()
	x.store.State.OrcaRunID = id
	x.store.Save()
	x.store.Mu.Unlock()
	return id, nil
}

func (x *Executor) mailbox(runID string) *mailbox {
	x.runOnce.Lock()
	defer x.runOnce.Unlock()
	if x.box == nil {
		x.box = &mailbox{client: x.client, runID: runID, wait: time.Duration(x.cfg.Orca.CheckWaitMS) * time.Millisecond, loaded: map[string]bool{}}
	}
	return x.box
}

// Run はワーカーを 1 ターン実行する。
func (x *Executor) Run(req engine.WorkerRunRequest) (engine.WorkerOutcome, error) {
	runID, err := x.ensureRun()
	if err != nil {
		return engine.WorkerOutcome{}, err
	}
	// 前のプロセスが起動の途中で中断して残したターミナルがあれば、閉じたことを確かめてから続ける。
	// 片付けるのは、このプロセスが始まる前からの記録だけ（全ワーカーの起動前に 1 回だけ行う）
	x.cleanup.Do(func() { x.cleanOK = x.Cleanup() })
	if !x.cleanOK {
		return engine.WorkerOutcome{}, &engine.FatalError{Msg: "起動の途中で中断したワーカーのターミナルを閉じられたことを確認できないため、実行を中止しました。Orca でターミナルを確認してください"}
	}
	specFile := filepath.Join(req.RuntimeDir, "spec.md")
	if err := os.WriteFile(specFile, []byte(req.Plan.Spec), 0o600); err != nil {
		return engine.WorkerOutcome{}, err
	}
	title := req.Plan.WorkerID + ": " + req.StepID
	var session *state.WorkerSession
	if req.AttachSession != nil {
		// 中断前に起動済みのワーカーへ再接続する。メッセージは既読にしていないので、中断の間に届いた worker_done なども読み直す
		session = req.AttachSession
		for _, q := range undeliveredQuestions(req.RuntimeDir) {
			if err := x.answerQuestion(req, q, func() error { return x.stopIfAborted(req, session) }); err != nil {
				return engine.WorkerOutcome{}, err
			}
		}
	} else {
		// CLI が入っていなければ、ターミナルを作らずに利用不可とする（次の候補へ切り替える）
		if !launch.CommandExists(req.Plan.CLICommand, x.environ) {
			return engine.WorkerOutcome{Status: "failure", Session: x.deadSession(req), Unavailable: fmt.Sprintf("CLI %q が見つかりません", req.Plan.CLICommand)}, nil
		}
		// サンドボックスの外で起動する nono は、Orca ターミナルの PATH で探させない
		if len(req.Plan.Argv) == 0 || !filepath.IsAbs(req.Plan.Argv[0]) {
			return engine.WorkerOutcome{}, &Error{Msg: "起動するコマンド（nono、または nono.enabled: false のときは CLI）を絶対パスに解決できないため、ワーカーを起動できません"}
		}
		s, attempt, unavailable, err := x.launch(runID, req, specFile, title)
		if err != nil {
			return engine.WorkerOutcome{}, err
		}
		if unavailable != "" {
			return engine.WorkerOutcome{Status: "failure", Session: x.deadSession(req), Unavailable: unavailable}, nil
		}
		session = s
		// 先にセッションとして記録してから、起動途中の記録を外す（間で中断しても、ターミナルを見失わない）
		req.OnStarted(session)
		x.untrackAttempt(attempt)
	}
	return x.waitForCompletion(runID, session, req)
}

func (x *Executor) deadSession(req engine.WorkerRunRequest) *state.WorkerSession {
	return &state.WorkerSession{WorkerID: req.Plan.WorkerID, CLI: req.Plan.CLI, Worktree: req.Plan.Worktree, Closed: true}
}

func isOrcaFailure(err error) bool {
	var oe *Error
	return errors.As(err, &oe) && oe.Receipt != nil && oe.Receipt["ok"] == false
}

// launch は nono サンドボックス内でエージェント CLI を起動したターミナルを作り、監督下ワーカーとして開始する。
// 起動できなかった場合は、作ったターミナルを閉じて利用不可の理由を返す。
func (x *Executor) launch(runID string, req engine.WorkerRunRequest, specFile, title string) (*state.WorkerSession, string, string, error) {
	if req.Aborted != nil {
		if err := req.Aborted(); err != nil {
			return nil, "", "", err
		}
	}
	// 応答を受け取る前に中断した場合に備え、作成の試行を記録する（作られたかを確かめられないため、再開時は停止未確認として扱う）
	attempt := x.trackAttempt(req.Plan.Worktree)
	term, err := x.client.Call([]string{"terminal", "create", "--worktree", "path:" + req.Plan.Worktree, "--title", title, "--command", req.Plan.ShellCommand}, CallOptions{})
	if err != nil {
		// Orca が作成の失敗を返した（ok: false）なら、ターミナルは作られていない。次の候補へ切り替えられる
		if isOrcaFailure(err) {
			x.untrackAttempt(attempt)
			return nil, "", "ターミナルを作れませんでした: " + err.Error(), nil
		}
		// 応答を受け取れなかった。作られたかも、どのターミナルかも確かめられないので、何も閉じずに実行を中止する
		return nil, "", "", x.unconfirmed("ターミナルを作れたかを確かめられないため、実行を中止しました: " + err.Error())
	}
	handle := FindString(term, []string{"handle", "terminalHandle", "terminal"}, nil)
	if handle == "" {
		return nil, "", "", x.unconfirmed("terminal create の応答からターミナルハンドルを取得できないため、実行を中止しました")
	}
	x.setAttemptHandle(attempt, handle)
	start, err := func() (map[string]any, error) {
		tui := time.Duration(x.cfg.Orca.TUIIdleTimeoutMS) * time.Millisecond
		w, _ := x.client.Call([]string{"terminal", "wait", "--terminal", handle, "--for", "tui-idle", "--timeout-ms", fmt.Sprint(x.cfg.Orca.TUIIdleTimeoutMS)},
			CallOptions{Timeout: tui + 60*time.Second, AllowFailure: true})
		// 信頼確認などの画面で止まっていれば、ワーカーを開始せずに失敗にする
		res, _ := w["result"].(map[string]any)
		wait, _ := res["wait"].(map[string]any)
		if w["ok"] == false || wait["satisfied"] != true {
			reason, _ := wait["blockedReason"].(string)
			if reason == "" {
				reason = FindString(w, []string{"message"}, nil)
			}
			if reason == "" {
				reason = "不明"
			}
			return nil, &Error{Msg: "エージェントが入力を受け付ける状態になりませんでした（" + reason + "）"}
		}
		// 準備を待っている間に実行全体が中止されていれば、タスクを投入しない
		if req.Aborted != nil {
			if err := req.Aborted(); err != nil {
				return nil, &errAbortedLaunch{reason: err}
			}
		}
		// 失敗した worker-start は自動で再試行しない（Orca の指示に従うため）
		return x.client.Call([]string{"orchestration", "worker-start", "--run", runID, "--spec-file", specFile, "--task-title", title, "--terminal", handle, "--keep-open"}, CallOptions{})
	}()
	if err != nil {
		// 起動の途中で失敗したら、作ったターミナルを残さない。閉じたことを確かめられなければ、実行を中止する
		if !x.closeTerminal(handle, req.Plan.Worktree) {
			return nil, "", "", x.unconfirmed(fmt.Sprintf("起動に失敗したターミナル %s を閉じられたことを確認できないため、実行を中止しました: %v", handle, err))
		}
		x.untrackAttempt(attempt)
		var al *errAbortedLaunch
		if errors.As(err, &al) {
			return nil, "", "", al.reason
		}
		return nil, "", err.Error(), nil
	}
	dispatchID := FindString(start, []string{"dispatchId"}, nil)
	taskID := FindString(start, []string{"taskId"}, nil)
	if dispatchID == "" {
		if !x.closeTerminal(handle, req.Plan.Worktree) {
			return nil, "", "", x.unconfirmed(fmt.Sprintf("worker-start の応答から Dispatch ID を取得できず、ターミナル %s を閉じられたことも確認できないため、実行を中止しました", handle))
		}
		x.untrackAttempt(attempt)
		return nil, "", "", &Error{Msg: "worker-start の応答から Dispatch ID を取得できませんでした", Receipt: start}
	}
	return &state.WorkerSession{WorkerID: req.Plan.WorkerID, CLI: req.Plan.CLI, Worktree: req.Plan.Worktree, DispatchID: dispatchID, TaskID: taskID, TerminalHandle: handle}, attempt, "", nil
}

// isMine はこのワーカーの今の Dispatch のメッセージか。Dispatch ID の一致を必須にし、Task ID があれば一致も確かめる。
// Orca の停止の通知は、対象のターミナルがこのワーカーのものであることを、
// ワーカーが送るもの（worker_done・question・ワーカーの escalation）は、送信元がこのワーカーのターミナルか Dispatch であることを確かめる。
func isMine(s *state.WorkerSession, m Message) bool {
	if s.DispatchID == "" || m.DispatchID != s.DispatchID {
		return false
	}
	if s.TaskID != "" && m.TaskID != "" && m.TaskID != s.TaskID {
		return false
	}
	if m.Type == "escalation" && m.StopReason != "" {
		return s.TerminalHandle != "" && m.Handle == s.TerminalHandle && m.From == s.TerminalHandle
	}
	return m.From != "" && (m.From == s.TerminalHandle || m.From == s.DispatchID)
}

func (x *Executor) waitForCompletion(runID string, s *state.WorkerSession, req engine.WorkerRunRequest) (engine.WorkerOutcome, error) {
	deadline := time.Now().Add(req.Timeout)
	box := x.mailbox(runID)
	rounds, nudges := 0, 0
	nudgeDue := false
	var lastScreen *string
	stop := func() error { return x.stopIfAborted(req, s) }
	fail := func(summary, unavailable string) engine.WorkerOutcome {
		return engine.WorkerOutcome{Status: "failure", Session: s, Summary: summary, HasSummary: true, Unavailable: unavailable}
	}
	for time.Now().Before(deadline) {
		if err := stop(); err != nil {
			return engine.WorkerOutcome{}, err
		}
		m, got, err := box.next(func(m Message) bool { return isMine(s, m) })
		if err != nil {
			return engine.WorkerOutcome{}, err
		}
		// 受信を待つ間に中止が決まっていれば、受け取ったものを扱わずに止める
		if err := stop(); err != nil {
			return engine.WorkerOutcome{}, err
		}
		if got && m.Type == "worker_done" {
			out := engine.WorkerOutcome{Status: "failure", Session: s}
			if m.Outcome == "succeeded" {
				out.Status = "success"
			}
			if m.HasBody {
				out.Summary, out.HasSummary = m.Body, true
			}
			if m.Outcome != "succeeded" && m.Outcome != "failed" {
				o := m.Outcome
				if o == "" {
					o = "なし"
				}
				out.Summary, out.HasSummary = fmt.Sprintf("worker_done の outcome が succeeded / failed ではありません（%s）", o), true
			}
			return out, nil
		}
		if got && m.Type == "question" {
			// 質問（orchestration ask）。回答を人間から受け取り、orchestration reply で返す（中断前に回答を届けたものは送り直さない）
			if exists(deliveredFile(req.RuntimeDir, m.ID)) {
				continue
			}
			text := m.Body
			if text == "" {
				text = m.Subject
			}
			if err := x.answerQuestion(req, questionRecord{ID: m.ID, Text: text}, stop); err != nil {
				return engine.WorkerOutcome{}, err
			}
			nudgeDue = false
			continue
		}
		if got && m.Type == "escalation" && m.StopReason == "" {
			// ワーカーが送った権限追加の要求。権限を追加した設定で起動し直すため、ここで完了待ちを終える
			body := m.Body
			return engine.WorkerOutcome{Status: "failure", Session: s, Summary: "ワーカーがサンドボックスの権限の追加を求めました", HasSummary: true, Escalation: &body}, nil
		}
		if got && m.Type == "escalation" {
			reason := m.StopReason
			// 前のターンの終了通知が遅れて、新しい Dispatch 宛てとして届くことがある。今エージェントが入力待ちでなければ無視する
			if reason == "finished" && !x.agentIdle(s) {
				continue
			}
			// 完了報告なしでターンを終えた（ワーカーは生きて待機している）。次の受信待ちでも届かなかったときに催促する
			if reason == "finished" && nudges < maxNudges {
				// レートリミットなどでターンが終わった場合は、催促しても進まないのですぐに切り替える
				if u := x.detectUnavailable(s); u != "" {
					x.Release(s)
					return fail("ワーカーが完了報告なしでターンを終えました", u), nil
				}
				nudgeDue = true
				continue
			}
			// 人の操作待ち・exited・lost など、または促しても完了報告がない。再利用できないので後片付けする（画面はターミナルを閉じる前に読む）
			u := x.detectUnavailable(s)
			x.Release(s)
			r := reason
			if r == "" {
				r = "理由不明"
			}
			return fail(fmt.Sprintf("ワーカーが完了報告なしで停止しました（%s）", r), u), nil
		}
		if !got && nudgeDue {
			// 通知の後、1 回待っても worker_done が届かなかったので、orchestration で催促する
			nudgeDue = false
			nudges++
			if err := stop(); err != nil {
				return engine.WorkerOutcome{}, err
			}
			f := filepath.Join(req.RuntimeDir, fmt.Sprintf("nudge-%d.md", nudges))
			_ = os.WriteFile(f, []byte("このタスクの完了報告（worker_done）がまだ届いていません。タスクと実行プロトコルを読み直し、"+
				"作業が終わっていれば、実行プロトコルが戻り値を求めている場合は書き出してから、worker_done を送ってください。終わっていなければ作業を続けてください。"+
				"質問がある場合は orchestration ask で送ってください。"), 0o600)
			_, _ = x.client.Call([]string{"orchestration", "send", "--run", runID, "--to", "dispatch:" + s.DispatchID, "--subject", "完了報告のお願い", "--body-file", f}, CallOptions{AllowFailure: true})
			continue
		}
		// 定期的な確認（約 1 分ごと）
		rounds++
		if rounds%idleCheckRounds == 0 {
			// ワーカーのタスクが確定していないか（worker_done の取りこぼし、ターミナルが終了した場合など）
			switch x.settledTaskOutcome(runID, s.TaskID) {
			case "success":
				return engine.WorkerOutcome{Status: "success", Session: s}, nil
			case "failure":
				u := x.detectUnavailable(s)
				x.Release(s)
				return fail("ワーカーのタスクが完了報告なしで失敗として確定しました", u), nil
			}
			// ターン終了の通知が届かない場合に備え、画面が前回の確認から変わっておらず、末尾が利用不可の表示に一致すれば切り替える
			var screen []string
			var snap *string
			if s.TerminalHandle != "" {
				if lines, ok := x.readScreen(s.TerminalHandle); ok {
					screen = lines
					j := strings.Join(lines, "\n")
					snap = &j
				}
			}
			if snap != nil && lastScreen != nil && *snap == *lastScreen {
				if u := x.matchScreen(s, screen); u != "" && x.agentIdle(s) {
					x.Release(s)
					return fail("ワーカーが完了報告なしで止まっています", u), nil
				}
			}
			lastScreen = snap
		}
	}
	u := x.detectUnavailable(s)
	x.Release(s)
	return fail(fmt.Sprintf("ワーカーが %d 分以内に完了しませんでした", int(req.Timeout.Minutes())), u), nil
}

// stopIfAborted は、実行全体が中止されていれば、ワーカーを止めて中止の理由を返す（止められなければ停止未確認を残す）。
func (x *Executor) stopIfAborted(req engine.WorkerRunRequest, s *state.WorkerSession) error {
	if req.Aborted == nil {
		return nil
	}
	err := req.Aborted()
	if err == nil {
		return nil
	}
	if !x.Release(s) {
		x.store.Mu.Lock()
		x.store.State.StopUnconfirmed = true
		x.store.Save()
		x.store.Mu.Unlock()
	}
	return err
}

// answerQuestion はワーカーの質問を人間へ取り次ぎ、回答を orchestration reply で返す。
// 受け取った質問は先に記録し、回答を届けてから届けた印を残す（途中で中断しても、再開時に同じ質問の回答待ちへつなぐ）。
func (x *Executor) answerQuestion(req engine.WorkerRunRequest, q questionRecord, beforeSend func() error) error {
	qf := questionFile(req.RuntimeDir, q.ID)
	if !exists(qf) {
		b, _ := json.Marshal(q)
		if err := os.WriteFile(qf, b, 0o600); err != nil {
			return err
		}
	}
	answer, err := req.OnQuestion(engine.Question{ID: q.ID, Text: q.Text})
	if err != nil {
		return err
	}
	// 回答を送る直前にも中止を確かめる
	if err := beforeSend(); err != nil {
		return err
	}
	f := filepath.Join(req.RuntimeDir, "answer-"+safeID(q.ID)+".txt")
	if err := os.WriteFile(f, []byte(answer), 0o600); err != nil {
		return err
	}
	if _, err := x.client.Call([]string{"orchestration", "reply", "--id", q.ID, "--body-file", f}, CallOptions{}); err != nil {
		return err
	}
	return os.WriteFile(deliveredFile(req.RuntimeDir, q.ID), []byte(answer), 0o600)
}

// readScreen はターミナルに表示されている画面の行を返す（`orca terminal read --screen` の result.terminal.tail）。
func (x *Executor) readScreen(handle string) ([]string, bool) {
	r, _ := x.client.Call([]string{"terminal", "read", "--terminal", handle, "--screen"}, CallOptions{AllowFailure: true, NoReceipt: true})
	res, _ := r["result"].(map[string]any)
	term, _ := res["terminal"].(map[string]any)
	tail, ok := term["tail"].([]any)
	if !ok {
		return nil, false
	}
	var out []string
	for _, l := range tail {
		if s, ok := l.(string); ok {
			out = append(out, s)
		}
	}
	return out, true
}

// detectUnavailable は、完了報告なしで止まったワーカーの画面末尾から、エージェントが利用できない状態かを判定する。
func (x *Executor) detectUnavailable(s *state.WorkerSession) string {
	if s.TerminalHandle == "" {
		return ""
	}
	a := x.cfg.CLIs[s.CLI]
	if a == nil || len(a.UnavailablePatterns) == 0 {
		return ""
	}
	lines, ok := x.readScreen(s.TerminalHandle)
	if !ok {
		return ""
	}
	return x.matchScreen(s, lines)
}

// matchScreen は画面の末尾が利用不可パターンに一致すれば理由を返す。理由には一致したパターンだけを残す。
func (x *Executor) matchScreen(s *state.WorkerSession, lines []string) string {
	a := x.cfg.CLIs[s.CLI]
	if a == nil {
		return ""
	}
	if len(lines) > screenTailLines {
		lines = lines[len(lines)-screenTailLines:]
	}
	if p := MatchUnavailablePattern(lines, a.UnavailablePatterns); p != "" {
		return fmt.Sprintf("エージェントが利用できない状態です（画面が利用不可パターン /%s/ に一致）", p)
	}
	return ""
}

// agentIdle はエージェントが入力待ち（ターンを終えて止まっている）かを Orca に確かめる。
func (x *Executor) agentIdle(s *state.WorkerSession) bool {
	if s.TerminalHandle == "" {
		return false
	}
	w, _ := x.client.Call([]string{"terminal", "wait", "--terminal", s.TerminalHandle, "--for", "tui-idle", "--timeout-ms", "3000"}, CallOptions{Timeout: 60 * time.Second, AllowFailure: true})
	res, _ := w["result"].(map[string]any)
	wait, _ := res["wait"].(map[string]any)
	return wait["satisfied"] == true
}

// Release は Dispatch を確定させ、ランタイムが作ったターミナルを閉じる。ターミナルが一覧から消えたことを確かめられたら true。
func (x *Executor) Release(s *state.WorkerSession) bool {
	if s == nil {
		return true
	}
	if !s.Closed && s.DispatchID != "" {
		_, _ = x.client.Call([]string{"orchestration", "worker-abandon", "--dispatch", s.DispatchID}, CallOptions{AllowFailure: true, Timeout: stopCallTimeout})
	}
	ok := true
	if s.TerminalHandle != "" {
		ok = x.closeTerminal(s.TerminalHandle, s.Worktree)
	}
	if ok {
		s.Closed = true
	}
	return ok
}

func (x *Executor) trackAttempt(worktree string) string {
	id := state.RandomHex(16)
	x.store.Mu.Lock()
	defer x.store.Mu.Unlock()
	x.store.State.LaunchingTerminals = append(x.store.State.LaunchingTerminals, state.LaunchingTerminal{ID: id, Worktree: worktree})
	x.store.Save()
	return id
}

func (x *Executor) setAttemptHandle(id, handle string) {
	x.store.Mu.Lock()
	defer x.store.Mu.Unlock()
	for i := range x.store.State.LaunchingTerminals {
		if x.store.State.LaunchingTerminals[i].ID == id {
			x.store.State.LaunchingTerminals[i].Handle = handle
		}
	}
	x.store.Save()
}

func (x *Executor) untrackAttempt(id string) {
	x.store.Mu.Lock()
	defer x.store.Mu.Unlock()
	var rest []state.LaunchingTerminal
	for _, t := range x.store.State.LaunchingTerminals {
		if t.ID != id {
			rest = append(rest, t)
		}
	}
	x.store.State.LaunchingTerminals = rest
	x.store.Save()
}

// unconfirmed は停止未確認を記録し、実行全体を中止するエラーを返す。
func (x *Executor) unconfirmed(msg string) error {
	x.store.Mu.Lock()
	x.store.State.StopUnconfirmed = true
	x.store.Save()
	x.store.Mu.Unlock()
	return &engine.FatalError{Msg: msg}
}

// Cleanup は起動の途中で中断して残ったターミナルを閉じる。すべて閉じたことを確かめられたら true（確かめられなければ停止未確認を記録する）。
// 作成の応答を受け取る前に中断した試行は、作られたターミナルを特定できないので、閉じたことにせず停止未確認とする。
func (x *Executor) Cleanup() bool {
	x.store.Mu.Lock()
	list := append([]state.LaunchingTerminal(nil), x.store.State.LaunchingTerminals...)
	x.store.Mu.Unlock()
	ok := true
	for _, t := range list {
		if t.Handle != "" && x.closeTerminal(t.Handle, t.Worktree) {
			x.untrackAttempt(t.ID)
		} else {
			ok = false
		}
	}
	if !ok {
		x.store.Mu.Lock()
		x.store.State.StopUnconfirmed = true
		x.store.Save()
		x.store.Mu.Unlock()
	}
	return ok
}

// closeTerminal はターミナルを閉じ、その worktree のターミナル一覧から消えたことを確かめる。
func (x *Executor) closeTerminal(handle, worktree string) bool {
	live := func() (bool, bool) {
		r, _ := x.client.Call([]string{"terminal", "list", "--worktree", "path:" + worktree}, CallOptions{AllowFailure: true, Timeout: stopCallTimeout})
		res, _ := r["result"].(map[string]any)
		terms, ok := res["terminals"].([]any)
		if !ok {
			return false, false
		}
		for _, t := range terms {
			if m, _ := t.(map[string]any); m["handle"] == handle {
				return true, true
			}
		}
		return false, true
	}
	if alive, known := live(); known && !alive {
		return true
	}
	c, _ := x.client.Call([]string{"terminal", "close", "--terminal", handle}, CallOptions{AllowFailure: true, Timeout: stopCallTimeout})
	res, _ := c["result"].(map[string]any)
	cl, _ := res["close"].(map[string]any)
	// PTY（その中の nono とエージェント CLI）を止めたこと、かつ一覧から消えたことを確かめる
	if cl["ptyKilled"] != true {
		return false
	}
	alive, known := live()
	return known && !alive
}

// settledTaskOutcome はタスクが完了・失敗で確定していればその結果を返す。
func (x *Executor) settledTaskOutcome(runID, taskID string) string {
	if taskID == "" {
		return ""
	}
	r, _ := x.client.Call([]string{"orchestration", "task-list", "--run", runID}, CallOptions{AllowFailure: true})
	var status string
	walk(r, func(_ string, v any, parent map[string]any) bool {
		if s, ok := v.(string); ok && s == taskID {
			if st, ok := parent["status"].(string); ok {
				status = st
				return true
			}
		}
		return false
	})
	switch status {
	case "completed":
		return "success"
	case "failed", "cancelled", "canceled":
		return "failure"
	}
	return ""
}
