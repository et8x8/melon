// Package enginetest は、テスト用の偽のワーカー実行器を提供する（Orca を使わずにシナリオどおりに振る舞う）。
package enginetest

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/et8x8/melon/internal/engine"
	"github.com/et8x8/melon/internal/state"
)

// Response は偽ワーカーの 1 回分の応答。
type Response struct {
	Status string
	// Outputs は output.json に書く戻り値。
	Outputs map[string]any
	// Write は worktree に書き込むファイル（パス → 内容）。
	Write map[string]string
	// Learnings は learnings.md に書く内容。
	Learnings string
	// Escalation は権限追加の要求（JSON にして返す）。
	Escalation map[string]any
	Summary    string
	// Unavailable は利用不可として返す理由。
	Unavailable string
	// Question は完了の前に人間へ送る質問。
	Question string
	// Files は出力ディレクトリに書くその他のファイル（接頭辞を除いた名前 → 内容。例: handover.md）。
	Files map[string]string
	// Err は起動した後に返す実行器のエラー。
	Err error
	// Hook は応答の前に呼ばれる（テストで worktree の改ざんなどを行う）。
	Hook func(req engine.WorkerRunRequest)
}

// Call は呼び出しの記録。
type Call struct {
	Key, StepID, WorkerID, CLI string
	Resumed, Attached          bool
	Argv                       []string
	Env                        map[string]string
	Prompt                     string
	Model, Effort              string
	ProfilePath                string
	Answer                     string
}

// Executor は偽のワーカー実行器。応答はステップ ID（なければワーカー ID）で引き、順に消費する（尽きたら最後を繰り返す）。
type Executor struct {
	mu        sync.Mutex
	Responses map[string][]Response
	cursor    map[string]int
	seq       int
	Calls     []Call
	Released  []state.WorkerSession
	// ReleaseFails なら停止を確かめられないことにする。
	ReleaseFails bool
}

// New は偽のワーカー実行器を作る。
func New(responses map[string][]Response) *Executor {
	return &Executor{Responses: responses, cursor: map[string]int{}}
}

// Run は応答どおりに振る舞う。
func (x *Executor) Run(req engine.WorkerRunRequest) (engine.WorkerOutcome, error) {
	p := req.Plan
	x.mu.Lock()
	call := Call{Key: req.Key, StepID: req.StepID, WorkerID: p.WorkerID, CLI: p.CLI, Resumed: p.Resumed, Attached: req.AttachSession != nil,
		Argv: p.Argv, Env: p.Env, Prompt: p.Spec, Model: p.Model, Effort: p.Effort, ProfilePath: p.ProfilePath}
	name := req.StepID
	if _, ok := x.Responses[name]; !ok {
		name = p.WorkerID
	}
	list := x.Responses[name]
	i := x.cursor[name]
	x.cursor[name] = i + 1
	r := Response{Status: "success"}
	if len(list) > 0 {
		if i >= len(list) {
			i = len(list) - 1
		}
		r = list[i]
	}
	x.seq++
	seq := x.seq
	x.mu.Unlock()
	if r.Hook != nil {
		r.Hook(req)
	}
	for rel, content := range r.Write {
		f := filepath.Join(p.Worktree, rel)
		_ = os.MkdirAll(filepath.Dir(f), 0o755)
		_ = os.WriteFile(f, []byte(content), 0o644)
	}
	if r.Unavailable != "" {
		x.record(call)
		s := req.AttachSession
		if s == nil {
			s = &state.WorkerSession{WorkerID: p.WorkerID, CLI: p.CLI, Worktree: p.Worktree}
		}
		return engine.WorkerOutcome{Status: "failure", Session: s, Unavailable: r.Unavailable}, nil
	}
	s := req.AttachSession
	if s == nil {
		s = &state.WorkerSession{WorkerID: p.WorkerID, CLI: p.CLI, Worktree: p.Worktree, FakeSessionID: fmt.Sprintf("fake-%d", seq), DispatchID: fmt.Sprintf("dispatch-%d", seq), TerminalHandle: fmt.Sprintf("term-%d", seq)}
	}
	req.OnStarted(s)
	if r.Err != nil {
		x.record(call)
		return engine.WorkerOutcome{}, r.Err
	}
	if r.Question != "" {
		ans, err := req.OnQuestion(engine.Question{ID: fmt.Sprintf("q-%d", seq), Text: r.Question})
		if err != nil {
			x.record(call)
			return engine.WorkerOutcome{}, err
		}
		call.Answer = ans
	}
	// 本物の Claude Code と同じく、起動時に指定した ID の会話の記録を隔離設定ディレクトリに作る
	for j, a := range p.Argv {
		if a == "--session-id" && j+1 < len(p.Argv) {
			if dir := p.Env["CLAUDE_CONFIG_DIR"]; dir != "" {
				d := filepath.Join(dir, "projects", "fake")
				_ = os.MkdirAll(d, 0o700)
				_ = os.WriteFile(filepath.Join(d, p.Argv[j+1]+".jsonl"), []byte("{}\n"), 0o600)
			}
		}
	}
	pre := p.OutputPrefix
	if r.Outputs != nil {
		b, _ := json.Marshal(r.Outputs)
		_ = os.WriteFile(filepath.Join(req.OutputDir, pre+"output.json"), b, 0o644)
	}
	if r.Learnings != "" {
		_ = os.WriteFile(filepath.Join(req.OutputDir, pre+"learnings.md"), []byte(r.Learnings), 0o644)
	}
	for n, c := range r.Files {
		_ = os.WriteFile(filepath.Join(req.OutputDir, pre+n), []byte(c), 0o644)
	}
	x.record(call)
	status := r.Status
	if status == "" {
		status = "success"
	}
	out := engine.WorkerOutcome{Status: status, Session: s, Summary: r.Summary, HasSummary: r.Summary != ""}
	if r.Escalation != nil {
		b, _ := json.Marshal(r.Escalation)
		e := string(b)
		out.Status = "failure"
		out.Escalation = &e
	}
	return out, nil
}

func (x *Executor) record(c Call) {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.Calls = append(x.Calls, c)
}

// Release は停止を記録する。
func (x *Executor) Release(s *state.WorkerSession) bool {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.Released = append(x.Released, *s)
	return !x.ReleaseFails
}

// Cleanup は何もしない。
func (x *Executor) Cleanup() bool { return true }

// CallsFor はステップ ID の呼び出しを返す。
func (x *Executor) CallsFor(stepID string) []Call {
	x.mu.Lock()
	defer x.mu.Unlock()
	var out []Call
	for _, c := range x.Calls {
		if c.StepID == stepID {
			out = append(out, c)
		}
	}
	return out
}
