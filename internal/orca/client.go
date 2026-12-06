// Package orca は Orca CLI 連携（薄いアダプタ）。
// worktree 作成、ターミナル起動、監督下ワーカーの開始、メールボックス待ち（worker_done・ask・escalation）、
// 質問への返信（reply）、催促（send）を Orca の orchestration に委譲する。
// Orca の応答形式の変化に備え、値は応答 JSON から寛容に探索し、生の応答は .state/ に保存する。
package orca

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/et8x8/melon/internal/config"
)

// Error は Orca の呼び出しの失敗。Receipt は Orca が正式に返した応答（ok: false など）があるときだけ設定する。
type Error struct {
	Msg     string
	Receipt map[string]any
}

func (e *Error) Error() string { return e.Msg }

// CallTimeout は orca の呼び出しの既定の期限。
const CallTimeout = 120 * time.Second

// Client は orca CLI を呼ぶ。
type Client struct {
	Cmd string
	// CmdErr は orca CLI を解決できなかった理由（設定されていれば、すべての呼び出しが失敗する）。
	CmdErr      error
	Environment string
	ReceiptsDir string
	mu          sync.Mutex
	seq         int
}

// NewClient はクライアントを作る。receiptsDir が空なら応答を保存しない。
func NewClient(cfg *config.Config, receiptsDir string) *Client {
	if receiptsDir != "" {
		_ = os.MkdirAll(receiptsDir, 0o700)
	}
	cmd, err := cfg.OrcaCommand()
	return &Client{Cmd: cmd, CmdErr: err, Environment: cfg.Orca.Environment, ReceiptsDir: receiptsDir}
}

// CallOptions は Call のオプション。
type CallOptions struct {
	Timeout time.Duration
	// AllowFailure なら、失敗を {ok: false, error} として返す（エラーにしない）。
	AllowFailure bool
	// NoReceipt なら応答を保存しない（画面の内容などワーカーが出力した文字列を含むとき）。
	NoReceipt bool
}

// Call は orca コマンドを実行して JSON 応答を返す。--environment と --json は自動で付ける。
// 期限を過ぎたら止める。成功とみなすのは、Orca が ok: true の JSON を返したときだけ。
func (c *Client) Call(args []string, o CallOptions) (map[string]any, error) {
	full := append(append([]string(nil), args...), "--environment", c.Environment, "--json")
	limit := o.Timeout
	if limit == 0 {
		limit = CallTimeout
	}
	fail := func(msg string, receipt map[string]any) (map[string]any, error) {
		if o.AllowFailure {
			return map[string]any{"ok": false, "error": map[string]any{"message": msg}}, nil
		}
		name := strings.Join(args[:min(2, len(args))], " ")
		return nil, &Error{Msg: fmt.Sprintf("orca %s: %s", name, msg), Receipt: receipt}
	}
	if c.CmdErr != nil {
		return fail(c.CmdErr.Error(), nil)
	}
	cmd := exec.Command(c.Cmd, full...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &limitWriter{w: &stdout, n: 32 * 1024 * 1024}
	cmd.Stderr = &limitWriter{w: &stderr, n: 1024 * 1024}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return fail("orca を起動できません: "+err.Error(), nil)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var werr error
	select {
	case werr = <-done:
	case <-time.After(limit):
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
		go func() {
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
				<-done
			}
		}()
		return fail(fmt.Sprintf("%d 秒以内に応答がありませんでした", int(limit.Seconds())), nil)
	}
	var parsed map[string]any
	if s := strings.TrimSpace(stdout.String()); s != "" {
		if json.Unmarshal([]byte(s), &parsed) != nil {
			parsed = nil
		}
	}
	if !o.NoReceipt {
		body := any(parsed)
		if parsed == nil {
			body = map[string]any{"stdout": stdout.String(), "stderr": stderr.String()}
		}
		c.saveReceipt(args, body)
	}
	msg := FindString(parsed, []string{"message", "error"}, nil)
	if msg == "" {
		msg = strings.TrimSpace(stderr.String())
	}
	if werr != nil {
		if msg == "" {
			msg = werr.Error()
		}
		// シグナルで終わった（途中で止められた）なら、出力された JSON は応答として扱わない
		if ee, ok := werr.(*exec.ExitError); ok {
			if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
				return fail(msg, nil)
			}
		}
		return fail(msg, parsed)
	}
	if parsed == nil {
		return fail("orca の応答を JSON として読めません", nil)
	}
	if parsed["ok"] != true {
		if msg == "" {
			msg = "orca コマンドが失敗しました"
		}
		var receipt map[string]any
		if parsed["ok"] == false {
			receipt = parsed
		}
		return fail(msg, receipt)
	}
	return parsed, nil
}

type limitWriter struct {
	w *bytes.Buffer
	n int
}

func (l *limitWriter) Write(p []byte) (int, error) {
	if room := l.n - l.w.Len(); room > 0 {
		if len(p) > room {
			l.w.Write(p[:room])
		} else {
			l.w.Write(p)
		}
	}
	return len(p), nil
}

var nonAlnumDash = regexp.MustCompile(`[^A-Za-z0-9-]`)

func (c *Client) saveReceipt(args []string, body any) {
	if c.ReceiptsDir == "" {
		return
	}
	c.mu.Lock()
	c.seq++
	n := c.seq
	c.mu.Unlock()
	name := fmt.Sprintf("%04d-%s.json", n, nonAlnumDash.ReplaceAllString(strings.Join(args[:min(2, len(args))], "-"), ""))
	b, err := json.MarshalIndent(map[string]any{"args": args, "body": body}, "", "  ")
	if err != nil {
		return
	}
	_ = os.WriteFile(filepath.Join(c.ReceiptsDir, name), b, 0o600)
}

func walk(v any, visit func(key string, val any, parent map[string]any) bool) bool {
	switch x := v.(type) {
	case []any:
		for _, e := range x {
			if walk(e, visit) {
				return true
			}
		}
	case map[string]any:
		for _, k := range sortedKeys(x) {
			if visit(k, x[k], x) {
				return true
			}
			if walk(x[k], visit) {
				return true
			}
		}
	}
	return false
}

func sortedKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	// 深い探索の順序を安定させる
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j] < out[j-1]; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

// FindString は応答から、キーが keys のいずれかで（pattern があれば一致する）文字列の値を探す。
func FindString(v any, keys []string, pattern *regexp.Regexp) string {
	var found string
	walk(v, func(k string, x any, _ map[string]any) bool {
		s, ok := x.(string)
		if !ok {
			return false
		}
		for _, key := range keys {
			if k == key && (pattern == nil || pattern.MatchString(s)) {
				found = s
				return true
			}
		}
		return false
	})
	return found
}

// Message は check の応答のメッセージ。
type Message struct {
	ID         string
	Type       string
	From       string
	DispatchID string
	TaskID     string
	Outcome    string
	// StopReason は Orca が送るターン終了・停止の通知（escalation）の理由。ワーカーが送った escalation にはない。
	StopReason string
	Handle     string
	Body       string
	HasBody    bool
	Subject    string
}

var messageTypes = map[string]bool{"worker_done": true, "escalation": true, "question": true, "status": true, "heartbeat": true, "handoff": true, "merge_ready": true, "dispatch": true, "decision_gate": true}

// ExtractMessages は check の応答（result.messages）からメッセージを読む。応答の他の場所や、本文・payload の入れ子は探さない。
func ExtractMessages(v map[string]any) []Message {
	res, _ := v["result"].(map[string]any)
	list, _ := res["messages"].([]any)
	var out []Message
	seen := map[string]bool{}
	for _, x := range list {
		o, ok := x.(map[string]any)
		if !ok {
			continue
		}
		typ, _ := o["type"].(string)
		id, _ := o["id"].(string)
		if !messageTypes[typ] || id == "" || seen[id] {
			continue
		}
		seen[id] = true
		payload, _ := o["payload"].(map[string]any)
		own := func(k string) string { s, _ := payload[k].(string); return s }
		m := Message{ID: id, Type: typ, DispatchID: own("dispatchId"), TaskID: own("taskId"), Outcome: own("outcome"), StopReason: own("stopReason"), Handle: own("handle")}
		m.From, _ = o["from"].(string)
		m.Body, m.HasBody = o["body"].(string)
		m.Subject, _ = o["subject"].(string)
		out = append(out, m)
	}
	return out
}

// WorktreeIdentity はパスにある Orca の worktree の識別子を読む（なければ nil）。
func WorktreeIdentity(c *Client, path string) (instanceID, key string) {
	r, _ := c.Call([]string{"worktree", "show", "--worktree", "path:" + path}, CallOptions{AllowFailure: true})
	res, _ := r["result"].(map[string]any)
	w := res
	if inner, ok := res["worktree"].(map[string]any); ok {
		w = inner
	}
	id, _ := w["instanceId"].(string)
	ident, _ := w["identity"].(map[string]any)
	k, _ := ident["key"].(string)
	if id == "" || k == "" {
		return "", ""
	}
	return id, k
}

// CreateWorktree は Orca の worktree を作り、そのパスを返す。
func CreateWorktree(c *Client, repoPath, name, baseBranch, comment string) (string, error) {
	args := []string{"worktree", "create", "--repo", "path:" + repoPath, "--name", name, "--no-parent", "--setup", "skip"}
	if baseBranch != "" {
		args = append(args, "--base-branch", baseBranch)
	}
	if comment != "" {
		args = append(args, "--comment", comment)
	}
	r, err := c.Call(args, CallOptions{Timeout: 10 * time.Minute})
	if err != nil {
		return "", err
	}
	isDir := func(p string) bool {
		st, err := os.Stat(p)
		return err == nil && st.IsDir()
	}
	// 応答の result.worktree.path を使う（実機の応答形式）。リポジトリ自身のパスは worktree として受け付けない
	res, _ := r["result"].(map[string]any)
	w, _ := res["worktree"].(map[string]any)
	if p, ok := w["path"].(string); ok && filepath.IsAbs(p) && isDir(p) && filepath.Clean(p) != filepath.Clean(repoPath) {
		return p, nil
	}
	return "", &Error{Msg: "orca worktree create の応答の result.worktree.path から、作成した worktree のパスを特定できませんでした", Receipt: r}
}

// RemoveWorktree は識別子を指定して Orca の worktree を削除する（--force なし）。
func RemoveWorktree(c *Client, key string) error {
	_, err := c.Call([]string{"worktree", "rm", "--worktree", "identity:" + key}, CallOptions{Timeout: 5 * time.Minute})
	return err
}
