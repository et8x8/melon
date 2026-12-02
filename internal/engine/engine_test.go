package engine_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/et8x8/melon/internal/config"
	"github.com/et8x8/melon/internal/defs"
	"github.com/et8x8/melon/internal/engine"
	"github.com/et8x8/melon/internal/engine/enginetest"
	"github.com/et8x8/melon/internal/state"
)

const agents = `---
id: coder
kind: agent
description: x
---
candidates:
  - cli: claude
    model: cand1-model
    effort: high
    network_allow_domains: [first.example]
    prompts: [{inline: "第1候補の補足"}]
  - cli: codex
    model: cand2-model
    effort: low
    network_allow_domains: [second.example]
    prompts: [{inline: "第2候補の補足"}]
`

const implWorker = `---
id: impl
kind: worker
description: x
---
agent: agents/coder
prompts: [{inline: "実装担当"}]
sandbox:
  write_allow: ["${WORKTREE}"]
  network_allow_domains: [proxy.example]
allowed_diff_paths: ["**/*.go"]
`

const inspWorker = `---
id: insp
kind: worker
description: x
---
agent: { cli: claude, model: insp-model }
sandbox:
  write_allow: []
allowed_diff_paths: []
outputs:
  ok: { type: boolean }
  n: { type: integer }
`

type env struct {
	t      *testing.T
	dir    string
	wt     string
	store  *state.Store
	exec   *enginetest.Executor
	bin    string
	log    []string
	orcaUD string
}

func newEnv(t *testing.T, files map[string]string, responses map[string][]enginetest.Response) *env {
	t.Helper()
	all := map[string]string{"agents/coder.yaml": agents, "workers/impl.yaml": implWorker, "workers/insp.yaml": inspWorker}
	for k, v := range files {
		all[k] = v
	}
	dir := enginetest.DefDir(t, all)
	wt := enginetest.GitRepo(t, map[string]string{"main.go": "package main\n"})
	store, err := state.NewStore(dir, &state.RunState{RunID: "run-" + state.RandomHex(3), WorkflowID: "w", Worktree: wt, Status: "running"})
	if err != nil {
		t.Fatal(err)
	}
	return &env{t: t, dir: dir, wt: wt, store: store, exec: enginetest.New(responses), bin: enginetest.FakeBin(t, nil), orcaUD: enginetest.FakeOrcaUserData(t)}
}

func (e *env) environ() []string {
	var out []string
	for _, kv := range enginetest.Environ(e.bin) {
		if strings.HasPrefix(kv, "HOME=") {
			continue
		}
		out = append(out, kv)
	}
	// 利用者の認証情報を複製しないよう、HOME はテスト用の空のディレクトリにする
	return append(out, "HOME="+filepath.Join(e.dir, "home"), "MY_SECRET_TOKEN=s3cr3t", "ORCA_USER_DATA_PATH="+e.orcaUD)
}

func (e *env) run(workflowID string, inputs map[string]any) (engine.Outcome, error) {
	e.t.Helper()
	repo, err := defs.OpenRepo(e.dir)
	if err != nil {
		e.t.Fatal(err)
	}
	defer repo.Close()
	cfg, err := config.Load(repo.Root())
	if err != nil {
		e.t.Fatal(err)
	}
	f, err := repo.Workflow(workflowID)
	if err != nil {
		e.t.Fatal(err)
	}
	in, err := engine.ResolveInputs(f.Inputs, inputs, f.Def.RelPath)
	if err != nil {
		return engine.Outcome{}, err
	}
	eng := engine.New(engine.Deps{ControlDir: e.dir, Repo: repo, Config: cfg, Store: e.store, Workers: e.exec, Commands: engine.ShellRunner{},
		Log: func(s string) { e.log = append(e.log, s) }, Environ: e.environ(), YesandPath: "/usr/bin/true"})
	return eng.RunWorkflow(workflowID, in)
}

func (e *env) result(key string) *state.StepResult {
	e.t.Helper()
	j := e.store.State.Journal[key]
	if j == nil || j.Result == nil {
		e.t.Fatalf("%s の結果がありません", key)
	}
	return j.Result
}

func wf(body string) string {
	return "---\nid: w\nkind: workflow\ndescription: x\n---\n" + body
}

func TestTransitions(t *testing.T) {
	body := wf(`inputs:
  code: { default: "0" }
steps:
  - id: format
    type: command
    cmd: "exit ${inputs.code}"
    on_success: { next: test }
    on_failure: { finish: failure }
  - id: test
    type: command
    cmd: "echo ok"
`)
	e := newEnv(t, map[string]string{"workflows/w.yaml": body}, nil)
	out, err := e.run("w", map[string]any{"code": "0"})
	if err != nil || out.Status != "success" || e.result("test#1").Status != "success" {
		t.Fatalf("成功なら次へ: %+v %v", out, err)
	}
	e2 := newEnv(t, map[string]string{"workflows/w.yaml": body}, nil)
	out, err = e2.run("w", map[string]any{"code": "1"})
	if err != nil || out.Status != "failure" || e2.store.State.Journal["test#1"] != nil {
		t.Fatalf("失敗なら即座に失敗終了: %+v %v", out, err)
	}
}

func TestGroupAggregate(t *testing.T) {
	for _, c := range []struct{ vet, test, want, next string }{
		{"true", "true", "all_succeeded", "commit"},
		{"true", "false", "some_succeeded", "fix"},
		{"false", "false", "all_failed", "abort"},
	} {
		body := wf(`steps:
  - id: checks
    type: group
    execution: parallel
    steps:
      - { id: vet, type: command, cmd: "` + c.vet + `" }
      - { id: test, type: command, cmd: "` + c.test + `" }
    on_all_succeeded: { next: commit }
    on_some_succeeded: { next: fix }
    on_all_failed: { next: abort }
  - { id: commit, type: command, cmd: "true", on_success: { finish: success } }
  - { id: fix, type: command, cmd: "true", on_success: { finish: success } }
  - { id: abort, type: command, cmd: "true", on_success: { finish: success } }
`)
		e := newEnv(t, map[string]string{"workflows/w.yaml": body}, nil)
		if _, err := e.run("w", nil); err != nil {
			t.Fatal(err)
		}
		if got := e.result("checks#1").Aggregate; got != c.want {
			t.Errorf("aggregate = %s, want %s", got, c.want)
		}
		if e.store.State.Journal[c.next+"#1"] == nil {
			t.Errorf("%s へ遷移するべき", c.next)
		}
	}
}

func inspectWorkflow() string {
	return wf(`sessions:
  inspector: { worker: insp }
steps:
  - id: inspect
    type: worker
    session: inspector
    prompt: 確認して
    transitions:
      - when: "outputs.ok == true && outputs.n <= 10"
        next: approve
      - default:
        finish: failure
  - { id: approve, type: command, cmd: "true" }
`)
}

func TestOutputsSchemaAndTransitions(t *testing.T) {
	e := newEnv(t, map[string]string{"workflows/w.yaml": inspectWorkflow()}, map[string][]enginetest.Response{
		"inspect": {{Outputs: map[string]any{"ok": true, "n": 5}}},
	})
	out, err := e.run("w", nil)
	if err != nil || out.Status != "success" || e.store.State.Journal["approve#1"] == nil {
		t.Fatalf("スキーマ検証を通過して approve へ: %+v %v %v", out, err, e.log)
	}
	e2 := newEnv(t, map[string]string{"workflows/w.yaml": inspectWorkflow()}, map[string][]enginetest.Response{
		"inspect": {{Outputs: map[string]any{"ok": "yes", "n": 1.5}}},
	})
	out, _ = e2.run("w", nil)
	r := e2.result("inspect#1")
	if out.Status != "failure" || r.Status != "failure" || !strings.Contains(r.Errors, `"ok" の型が boolean`) || !strings.Contains(r.Errors, `"n" の型が integer`) {
		t.Fatalf("型不一致は失敗: %+v %s", out, r.Errors)
	}
}

func TestMaxStepsInStepFile(t *testing.T) {
	step := `---
id: loop
kind: step
description: x
---
max_steps: 5
steps:
  - id: a
    type: command
    cmd: "true"
    on_success: { next: a }
`
	body := wf(`steps:
  - id: call
    type: step
    uses: steps/loop
    on_failure: { next: after }
  - { id: after, type: command, cmd: "true" }
`)
	e := newEnv(t, map[string]string{"workflows/w.yaml": body, "steps/loop.yaml": step}, nil)
	out, err := e.run("w", nil)
	if err != nil || out.Status != "success" {
		t.Fatalf("%+v %v", out, err)
	}
	r := e.result("call#1")
	if r.Status != "failure" || !strings.Contains(r.Errors, "max_steps: 5") {
		t.Fatalf("再利用ステップは failure を返す: %+v", r)
	}
	if e.store.State.Journal["call#1/a#5"] == nil || e.store.State.Journal["call#1/a#6"] != nil {
		t.Fatal("6 ステップ目の実行前に止まるべき")
	}
}

func TestWhenSkipAndApproval(t *testing.T) {
	body := wf(`inputs:
  require: { type: boolean, default: true }
steps:
  - id: approve
    type: human_approval
    when: "${inputs.require}"
    message: "PR を作りますか？"
    on_success: { next: publish }
    on_failure: { finish: failure }
  - { id: publish, type: command, cmd: "true" }
`)
	e := newEnv(t, map[string]string{"workflows/w.yaml": body}, nil)
	out, err := e.run("w", map[string]any{"require": "false"})
	if err != nil || out.Status != "success" || e.result("approve#1").Status != "skipped" {
		t.Fatalf("when が偽ならスキップ: %+v %v", out, err)
	}
	for _, c := range []struct{ decision, want string }{{"approved", "success"}, {"rejected", "failure"}} {
		e := newEnv(t, map[string]string{"workflows/w.yaml": body}, nil)
		_, err := e.run("w", nil)
		var ps *engine.PauseSignal
		if !errors.As(err, &ps) || len(e.store.State.Pending) != 1 || e.store.State.Pending[0].Key != "approve#1" {
			t.Fatalf("承認待ちで一時停止するべき: %v", err)
		}
		e.store.Decide("approve#1", c.decision, "")
		out, err := e.run("w", nil)
		if err != nil || out.Status != c.want {
			t.Fatalf("%s: %+v %v", c.decision, out, err)
		}
	}
}

func implWorkflow(extra string) string {
	return wf(`model: override-model
effort: medium
sessions:
  implementer: { worker: impl, max_retries: 2 }
steps:
  - id: implement
    type: worker
    session: implementer
    prompt: 実装して
` + extra)
}

func TestFallbackToSecondCandidate(t *testing.T) {
	e := newEnv(t, map[string]string{"workflows/w.yaml": implWorkflow("")}, map[string][]enginetest.Response{
		"implement": {{Unavailable: "rate limit"}, {Write: map[string]string{"a.go": "package main\n"}}},
	})
	out, err := e.run("w", nil)
	if err != nil || out.Status != "success" {
		t.Fatalf("%+v %v %v", out, err, e.log)
	}
	calls := e.exec.CallsFor("implement")
	if len(calls) != 2 || calls[0].CLI != "claude" || calls[1].CLI != "codex" {
		t.Fatalf("第 2 候補へ切り替えるべき: %+v", calls)
	}
	// 第 1 候補は workflow の上書き、第 2 候補は候補自身の値
	if calls[0].Model != "override-model" || calls[0].Effort != "medium" || calls[1].Model != "cand2-model" || calls[1].Effort != "low" {
		t.Fatalf("model/effort の優先順位: %+v / %+v", calls[0], calls[1])
	}
	if !strings.Contains(calls[1].Prompt, "第2候補の補足") || strings.Contains(calls[1].Prompt, "第1候補の補足") {
		t.Fatal("第 2 候補の prompts が末尾に連結されるべき")
	}
	b, _ := os.ReadFile(calls[1].ProfilePath)
	var prof map[string]any
	_ = json.Unmarshal(b, &prof)
	domains, _ := prof["network"].(map[string]any)["allow_domain"].([]any)
	got := map[string]bool{}
	for _, d := range domains {
		got[d.(string)] = true
	}
	if !got["second.example"] || !got["proxy.example"] || got["first.example"] {
		t.Fatalf("第 2 候補の通信先がマージされるべき: %v", domains)
	}
	if e.store.State.Worktree != e.wt {
		t.Fatal("同じ worktree を維持するべき")
	}
}

func TestNoFallbackOnTaskFailureOrDiffViolation(t *testing.T) {
	for _, r := range []enginetest.Response{{Status: "failure", Summary: "できませんでした"}, {Write: map[string]string{"README.md": "x"}}} {
		e := newEnv(t, map[string]string{"workflows/w.yaml": implWorkflow("")}, map[string][]enginetest.Response{"implement": {r}})
		out, _ := e.run("w", nil)
		if out.Status != "failure" || len(e.exec.CallsFor("implement")) != 1 {
			t.Fatalf("フォールバックせず失敗: %+v", out)
		}
	}
	e := newEnv(t, map[string]string{"workflows/w.yaml": implWorkflow("")}, map[string][]enginetest.Response{"implement": {{Write: map[string]string{"README.md": "x"}}}})
	_, _ = e.run("w", nil)
	if r := e.result("implement#1"); !strings.Contains(r.Errors, "README.md") {
		t.Fatalf("範囲外の変更を検出するべき: %s", r.Errors)
	}
}

func TestAllCandidatesUnavailable(t *testing.T) {
	e := newEnv(t, map[string]string{"workflows/w.yaml": implWorkflow("")}, map[string][]enginetest.Response{"implement": {{Unavailable: "CLI がありません"}}})
	out, _ := e.run("w", nil)
	r := e.result("implement#1")
	if out.Status != "failure" || !strings.Contains(r.Errors, "候補 1（claude") || !strings.Contains(r.Errors, "候補 2（codex") {
		t.Fatalf("全候補の試行履歴を残して失敗: %s", r.Errors)
	}
}

func TestEffortUnsupportedIsIgnored(t *testing.T) {
	w := `---
id: oc
kind: worker
description: x
---
agent: { cli: opencode, effort: high }
`
	body := wf(`sessions:
  s: { worker: oc }
steps:
  - { id: a, type: worker, session: s, prompt: hi }
`)
	e := newEnv(t, map[string]string{"workflows/w.yaml": body, "workers/oc.yaml": w}, nil)
	out, err := e.run("w", nil)
	if err != nil || out.Status != "success" {
		t.Fatalf("%+v %v", out, err)
	}
	c := e.exec.CallsFor("a")[0]
	if c.Effort != "" || strings.Contains(strings.Join(c.Argv, " "), "high") || !strings.Contains(strings.Join(e.log, "\n"), "effort \"high\" を無視します") {
		t.Fatalf("警告して effort を省略するべき: %+v %v", c, e.log)
	}
}

func TestSessionSharingRetriesAndMapping(t *testing.T) {
	step := `---
id: fix-review
kind: step
description: x
---
sessions: [implementer]
steps:
  - { id: fix, type: worker, session: implementer, prompt: 直して }
`
	body := implWorkflow(`  - id: more
    type: worker
    session: implementer
    count_as_retry: false
    prompt: 追加指示
  - id: review
    type: step
    uses: steps/fix-review
    sessions: { implementer: implementer }
`)
	e := newEnv(t, map[string]string{"workflows/w.yaml": body, "steps/fix-review.yaml": step}, nil)
	out, err := e.run("w", nil)
	if err != nil || out.Status != "success" {
		t.Fatalf("%+v %v %v", out, err, e.log)
	}
	first := e.exec.CallsFor("implement")[0]
	fix := e.exec.CallsFor("fix")[0]
	id := argAfter(first.Argv, "--session-id")
	if id == "" || argAfter(fix.Argv, "--resume") != id || !fix.Resumed {
		t.Fatalf("同じ CLI セッション ID で再開するべき: %v / %v", first.Argv, fix.Argv)
	}
	if c := e.store.State.SessionCounts["implementer"]; c.Runs != 3 || c.Retries != 1 {
		t.Fatalf("count_as_retry: false は数えない: %+v", c)
	}
}

func argAfter(argv []string, flag string) string {
	for i, a := range argv {
		if a == flag && i+1 < len(argv) {
			return argv[i+1]
		}
	}
	return ""
}

func TestMaxRetriesExceeded(t *testing.T) {
	body := implWorkflow(`  - { id: r1, type: worker, session: implementer, prompt: a }
  - { id: r2, type: worker, session: implementer, prompt: b }
  - { id: r3, type: worker, session: implementer, prompt: c }
`)
	e := newEnv(t, map[string]string{"workflows/w.yaml": body}, nil)
	out, err := e.run("w", nil)
	if err != nil || out.Status != "failure" || !strings.Contains(out.Reason, "max_retries: 2") || e.store.State.Journal["r3#1"].Result != nil {
		t.Fatalf("3 回目の差し戻しで上限超過: %+v %v", out, err)
	}
}

func TestCompactInjectsHandoverAndClear(t *testing.T) {
	body := implWorkflow(`  - id: compact
    type: session
    session: implementer
    action: compact
    when: "sessions.implementer.exists && sessions.implementer.turns >= 1"
  - { id: after, type: worker, session: implementer, prompt: 続き }
  - { id: clear, type: session, session: implementer, action: clear }
  - { id: last, type: worker, session: implementer, prompt: 最後 }
`)
	body = strings.Replace(body, "max_retries: 2", "max_retries: 9", 1)
	e := newEnv(t, map[string]string{"workflows/w.yaml": body}, map[string][]enginetest.Response{
		"compact": {{Files: map[string]string{"handover.md": "## 引き継ぎ\n目的は X"}}},
	})
	out, err := e.run("w", nil)
	if err != nil || out.Status != "success" {
		t.Fatalf("%+v %v %v", out, err, e.log)
	}
	after := e.exec.CallsFor("after")[0]
	if after.Resumed || !strings.Contains(after.Prompt, "目的は X") {
		t.Fatalf("compact 後は新しい会話に引き継ぎメモを注入: resumed=%v", after.Resumed)
	}
	last := e.exec.CallsFor("last")[0]
	if last.Resumed || strings.Contains(last.Prompt, "目的は X") || strings.Contains(last.Prompt, "これまでの経緯") {
		t.Fatal("clear 後は真っさらな新しい会話")
	}
	if e.store.State.Sessions["implementer"].HandoverFile != "" {
		t.Fatal("clear で引き継ぎメモを破棄するべき")
	}
}

func TestEscalationPauseAndRelaunch(t *testing.T) {
	extra := filepath.Join(t.TempDir(), "extra")
	_ = os.MkdirAll(extra, 0o755)
	e := newEnv(t, map[string]string{"workflows/w.yaml": implWorkflow("")}, map[string][]enginetest.Response{
		"implement": {{Escalation: map[string]any{"read": []string{extra}, "domains": []string{"need.example"}, "reason": "依存の取得"}}, {}},
	})
	_, err := e.run("w", nil)
	var ps *engine.PauseSignal
	if !errors.As(err, &ps) {
		t.Fatalf("承認待ちで一時停止: %v", err)
	}
	p := e.store.State.Pending[0]
	if p.Kind != "escalation" || !strings.Contains(p.Message, "依存の取得") {
		t.Fatalf("要求内容と理由を表示: %+v", p)
	}
	key, err := state.ResolvePendingKey(e.store.State.Pending, "escalation")
	if err != nil {
		t.Fatal(err)
	}
	e.store.Decide(key, "approved", "")
	out, err := e.run("w", nil)
	if err != nil || out.Status != "success" {
		t.Fatalf("%+v %v %v", out, err, e.log)
	}
	calls := e.exec.CallsFor("implement")
	second := calls[len(calls)-1]
	b, _ := os.ReadFile(second.ProfilePath)
	if !strings.Contains(string(b), "need.example") || !strings.Contains(string(b), extra) {
		t.Fatalf("承認した権限を nono 設定へ追加して再起動: %s", b)
	}
	if !strings.Contains(second.Prompt, "権限を追加して再起動しました") || calls[0].Key != second.Key {
		t.Fatal("同じステップ・同じ worktree で再開するべき")
	}
}

func TestGitTamperingAborts(t *testing.T) {
	e := newEnv(t, map[string]string{"workflows/w.yaml": implWorkflow("")}, map[string][]enginetest.Response{
		"implement": {{Hook: func(req engine.WorkerRunRequest) {
			f, _ := os.OpenFile(filepath.Join(req.Plan.Worktree, ".git", "config"), os.O_APPEND|os.O_WRONLY, 0o644)
			_, _ = f.WriteString("[core]\n\tfsmonitor = evil\n")
			f.Close()
		}}},
	})
	out, err := e.run("w", nil)
	if err != nil || out.Status != "failure" || !strings.Contains(out.Reason, ".git が変更されました") {
		t.Fatalf(".git の改ざんで実行全体を中止: %+v %v", out, err)
	}
}

func TestSandboxedCommandUsesNonoAndMinimalEnv(t *testing.T) {
	body := wf(`steps:
  - id: test
    type: command
    sandbox: true
    cmd: 'echo "tok=$${MY_SECRET_TOKEN:-none}"'
`)
	e := newEnv(t, map[string]string{"workflows/w.yaml": body}, nil)
	out, err := e.run("w", nil)
	if err != nil || out.Status != "success" {
		t.Fatalf("%+v %v", out, err)
	}
	if got := *e.result("test#1").Stdout; got != "tok=none" {
		t.Fatalf("秘密情報を含む環境変数を渡さない: %q", got)
	}
	log, _ := os.ReadFile(filepath.Join(e.bin, "nono.log"))
	if !strings.Contains(string(log), "--profile") || !strings.Contains(string(log), "--silent") || !strings.Contains(string(log), "--allow-cwd") {
		t.Fatalf("nono 経由で実行するべき: %s", log)
	}
}

func TestParallelWorkersAndQuestion(t *testing.T) {
	w2 := strings.Replace(inspWorker, "id: insp", "id: insp2", 1)
	body := wf(`sessions:
  a: { worker: insp }
  b: { worker: insp2 }
steps:
  - id: g
    type: group
    execution: parallel
    steps:
      - { id: x, type: worker, session: a, prompt: hi }
      - { id: y, type: worker, session: b, prompt: hi }
`)
	resp := enginetest.Response{Outputs: map[string]any{"ok": true, "n": 1}}
	e := newEnv(t, map[string]string{"workflows/w.yaml": body, "workers/insp2.yaml": w2}, map[string][]enginetest.Response{"x": {resp}, "y": {resp}})
	out, err := e.run("w", nil)
	if err != nil || out.Status != "success" || e.result("g#1").Aggregate != "all_succeeded" {
		t.Fatalf("%+v %v %v", out, err, e.log)
	}
}

func TestSandboxedCommandStartsInCwd(t *testing.T) {
	body := wf(`steps:
  - id: sub
    type: command
    cmd: "mkdir -p sub"
  - id: pwd
    type: command
    sandbox: true
    cwd: sub
    cmd: "pwd -P"
`)
	e := newEnv(t, map[string]string{"workflows/w.yaml": body}, nil)
	if out, err := e.run("w", nil); err != nil || out.Status != "success" {
		t.Fatalf("%+v %v", out, err)
	}
	log, _ := os.ReadFile(filepath.Join(e.bin, "nono.log"))
	if !strings.Contains(string(log), "--workdir\n"+filepath.Join(e.wt, "sub")+"\n") {
		t.Fatalf("nono の --workdir は cwd にするべき:\n%s", log)
	}
	if got := *e.result("pwd#1").Stdout; got != filepath.Join(e.wt, "sub") {
		t.Fatalf("cwd で起動するべき: %s", got)
	}
}

func TestRuntimeRejectsParallelWriterWorkers(t *testing.T) {
	// 起動前検証を通さずに実行し、実効の権限で並列の書き込みを拒否することを確かめる
	body := wf(`sessions:
  w: { worker: impl }
  r: { worker: insp }
steps:
  - id: g
    type: group
    execution: parallel
    steps:
      - { id: x, type: worker, session: w, prompt: hi }
      - { id: y, type: worker, session: r, prompt: hi }
`)
	block := make(chan struct{})
	e := newEnv(t, map[string]string{"workflows/w.yaml": body}, map[string][]enginetest.Response{
		"x": {{Hook: func(engine.WorkerRunRequest) { <-block }}},
		"y": {{Hook: func(engine.WorkerRunRequest) { <-block }, Outputs: map[string]any{"ok": true, "n": 1}}},
	})
	// 先に起動したワーカーが動いている間に、もう一方が起動を試みるよう、しばらく止めてから再開させる
	go func() {
		sleepMs(500)
		close(block)
	}()
	_, _ = e.run("w", nil)
	r := e.result("g#1")
	if r.Aggregate != "some_succeeded" || !strings.Contains(r.Errors, "並列に起動できません") {
		t.Fatalf("書き込めるワーカーとほかのワーカーを同時に動かさない: %+v", r)
	}
}

func TestFatalErrorStopsRunningCommands(t *testing.T) {
	body := wf(`steps:
  - id: g
    type: group
    execution: parallel
    steps:
      - { id: evil, type: command, sandbox: true, cmd: "sleep 0.3; printf '[x]\\n' >> .git/config" }
      - { id: slow, type: command, sandbox: true, cmd: "sleep 30" }
`)
	e := newEnv(t, map[string]string{"workflows/w.yaml": body}, nil)
	start := nowSec()
	out, err := e.run("w", nil)
	if err != nil || out.Status != "failure" || !strings.Contains(out.Reason, ".git") {
		t.Fatalf("%+v %v", out, err)
	}
	if nowSec()-start > 10 {
		t.Fatal("ほかの分岐のコマンドも止めるべき")
	}
}

func TestControlProjectIgnoresRuntimeWrites(t *testing.T) {
	body := wf(`sessions:
  c: { worker: insp }
steps:
  - { id: a, type: worker, session: c, prompt: hi }
`)
	e := newEnv(t, map[string]string{"workflows/w.yaml": body}, map[string][]enginetest.Response{
		"a": {{Outputs: map[string]any{"ok": true, "n": 1}, Learnings: "学び"}},
	})
	// 運用定義ディレクトリ自身を worktree にする（予約 ID control）
	enginetest.Git(t, e.dir, "init", "-q")
	e.store.State.Worktree = e.dir
	out, err := e.run("w", nil)
	if err != nil || out.Status != "success" {
		t.Fatalf(".state/ とランタイムが書いた学びは差分検査から除く: %+v %v %s", out, err, e.result("a#1").Errors)
	}
}

func TestSessionModelOverrideAndRenamedMapping(t *testing.T) {
	step := `---
id: s2
kind: step
description: x
---
sessions: [implementer]
steps:
  - { id: inner, type: worker, session: implementer, prompt: hi }
`
	body := wf(`model: wf-model
sessions:
  backend: { worker: impl, model: session-model }
steps:
  - id: call
    type: step
    uses: steps/s2
    sessions: { implementer: backend }
`)
	e := newEnv(t, map[string]string{"workflows/w.yaml": body, "steps/s2.yaml": step}, nil)
	if out, err := e.run("w", nil); err != nil || out.Status != "success" {
		t.Fatalf("%+v %v", out, err)
	}
	c := e.exec.CallsFor("inner")[0]
	if c.Model != "session-model" || e.store.State.Sessions["backend"] == nil {
		t.Fatalf("sessions.<名前>.model が最優先で、別名のセッションへ割り当てる: %+v", c)
	}
}

func sleepMs(n int)   { time.Sleep(time.Duration(n) * time.Millisecond) }
func nowSec() float64 { return float64(time.Now().UnixNano()) / 1e9 }

func TestControlProjectRejectsWritingStateDir(t *testing.T) {
	body := wf(`sessions:
  c: { worker: impl }
steps:
  - { id: a, type: worker, session: c, prompt: hi }
  - { id: b, type: command, sandbox: true, cmd: "true" }
`)
	e := newEnv(t, map[string]string{"workflows/w.yaml": body}, nil)
	enginetest.Git(t, e.dir, "init", "-q")
	e.store.State.Worktree = e.dir
	out, _ := e.run("w", nil)
	if out.Status != "failure" || !strings.Contains(e.result("a#1").Errors, "状態ディレクトリ") || len(e.exec.Calls) != 0 {
		t.Fatalf("worktree 全体への書き込みは .state を含むため起動しない: %+v", out)
	}
}

func TestReleaseFailureAbortsParallelPrompt(t *testing.T) {
	body := wf(`sessions:
  r: { worker: insp }
steps:
  - id: g
    type: group
    execution: parallel
    steps:
      - { id: x, type: worker, session: r, prompt: hi }
      - { id: ask, type: human_approval, message: 待つ }
`)
	e := newEnv(t, map[string]string{"workflows/w.yaml": body}, map[string][]enginetest.Response{"x": {{Outputs: map[string]any{"ok": true, "n": 1}}}})
	e.exec.ReleaseFails = true
	repo, _ := defs.OpenRepo(e.dir)
	defer repo.Close()
	cfg, _ := config.Load(repo.Root())
	eng := engine.New(engine.Deps{ControlDir: e.dir, Repo: repo, Config: cfg, Store: e.store, Workers: e.exec, Commands: engine.ShellRunner{}, Environ: e.environ(),
		Prompt: func(_ string, abort <-chan struct{}) (string, error) { <-abort; return "", errors.New("中止") }})
	done := make(chan engine.Outcome, 1)
	go func() { out, _ := eng.RunWorkflow("w", nil); done <- out }()
	select {
	case out := <-done:
		if out.Status != "failure" || !e.store.State.StopUnconfirmed {
			t.Fatalf("停止未確認で実行全体を中止: %+v", out)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("停止未確認の致命的エラーで、並列の入力待ちも中止するべき")
	}
}

func TestExecutorErrorWithUnconfirmedStopIsFatal(t *testing.T) {
	e := newEnv(t, map[string]string{"workflows/w.yaml": implWorkflow("  - { id: next, type: command, cmd: \"true\" }\n")}, map[string][]enginetest.Response{
		"implement": {{Err: errors.New("受信に失敗")}},
	})
	e.exec.ReleaseFails = true
	out, err := e.run("w", nil)
	if err != nil || out.Status != "failure" || !strings.Contains(out.Reason, "停止できたことを確認できません") || !e.store.State.StopUnconfirmed {
		t.Fatalf("停止を確かめられなければ実行全体を中止: %+v %v", out, err)
	}
	if e.store.State.Journal["next#1"] != nil {
		t.Fatal("後続のステップへ進まない")
	}
}

func TestResumeSecondTurnStopsLeftoverWorkerWithoutDeadlock(t *testing.T) {
	body := implWorkflow(`  - { id: second, type: worker, session: implementer, prompt: 続き }
`)
	e := newEnv(t, map[string]string{"workflows/w.yaml": body}, nil)
	if out, err := e.run("w", nil); err != nil || out.Status != "success" {
		t.Fatalf("%+v %v", out, err)
	}
	// 2 ターン目のワーカーが動いている途中で中断した状態にする
	j := e.store.State.Journal["second#1"]
	j.Status, j.Result, j.Reported, j.TurnRecorded = "started", nil, nil, false
	j.Session.Closed = false
	live := *j.Session
	e.store.State.Sessions["implementer"].Live = &live
	e.store.State.SessionCounts = nil
	released := len(e.exec.Released)
	done := make(chan engine.Outcome, 1)
	go func() { out, _ := e.run("w", nil); done <- out }()
	select {
	case out := <-done:
		if out.Status != "success" || len(e.exec.Released) <= released {
			t.Fatalf("残ったワーカーを止めてから続けるべき: %+v", out)
		}
		calls := e.exec.CallsFor("second")
		if last := calls[len(calls)-1]; !last.Resumed || last.Attached {
			t.Fatalf("止めたワーカーは会話を再開して起動し直す: %+v", last)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("再開が戻らない（デッドロック）")
	}
}

func TestResumeCarriesAnsweredQuestionAndSettlesCodexSession(t *testing.T) {
	cw := `---
id: cx
kind: worker
description: x
---
agent: { cli: codex }
`
	body := wf(`sessions:
  s: { worker: cx }
steps:
  - { id: a, type: worker, session: s, prompt: 作業して }
`)
	e := newEnv(t, map[string]string{"workflows/w.yaml": body, "workers/cx.yaml": cw}, nil)
	if out, err := e.run("w", nil); err != nil || out.Status != "success" {
		t.Fatalf("%+v %v", out, err)
	}
	// 初回ターンの途中で中断した状態にする: 回答済みの質問と回答のない質問を残し、Codex の会話の記録を 1 件作る
	j := e.store.State.Journal["a#1"]
	j.Status, j.Result, j.Reported, j.TurnRecorded = "started", nil, nil, false
	j.Session.Closed = false
	empty := []string{}
	j.KnownSessionIDs = &empty
	rec := e.store.State.Sessions["s"]
	live := *j.Session
	rec.Live, rec.CLISessionID = &live, ""
	e.store.State.SessionCounts = nil
	e.store.State.Pending = []*state.Pending{
		{Key: "a#1:question-q1", Kind: "question", Message: "A と B のどちら？"},
		{Key: "a#1:question-q2", Kind: "question", Message: "未回答の質問"},
	}
	ans := engine.AnswerFile(e.store.Dir, "a#1:question-q1")
	_ = os.MkdirAll(filepath.Dir(ans), 0o700)
	_ = os.WriteFile(ans, []byte("A にする"), 0o600)
	id := "0b7e1c3a-aaaa-4bbb-8ccc-ddddeeeeffff"
	d := filepath.Join(rec.LaunchDir, "cli-config", "codex", "CODEX_HOME", "sessions", "2026", "01", "01")
	_ = os.MkdirAll(d, 0o700)
	_ = os.WriteFile(filepath.Join(d, "rollout-2026-01-01T00-00-00-"+id+".jsonl"), []byte("{}\n"), 0o600)

	out, err := e.run("w", nil)
	if err != nil || out.Status != "success" {
		t.Fatalf("%+v %v %v", out, err, e.log)
	}
	calls := e.exec.CallsFor("a")
	last := calls[len(calls)-1]
	if !last.Resumed || argAfter(last.Argv, "resume") != id {
		t.Fatalf("会話の記録と照合して会話を再開するべき: %v", last.Argv)
	}
	if !strings.Contains(last.Prompt, "A にする") || !strings.Contains(last.Prompt, "改めて完了報告") || strings.Contains(last.Prompt, "未回答の質問") {
		t.Fatal("回答済みの質問は引き継ぎ、中断を伝える")
	}
	j = e.store.State.Journal["a#1"]
	if len(e.store.State.Pending) != 0 || len(j.CarriedAnswers) != 1 || len(j.DroppedQuestions) != 1 {
		t.Fatalf("引き継いだ情報を記録する: %+v %+v", e.store.State.Pending, j)
	}
}

func TestBackgroundProcessIsStoppedAfterCommand(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "alive")
	body := wf(`steps:
  - id: bg
    type: command
    cmd: "(sleep 1; touch ` + marker + `) >/dev/null 2>&1 &"
`)
	e := newEnv(t, map[string]string{"workflows/w.yaml": body}, nil)
	if out, err := e.run("w", nil); err != nil || out.Status != "success" {
		t.Fatalf("%+v %v", out, err)
	}
	time.Sleep(1500 * time.Millisecond)
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("コマンドの終了後に残ったプロセスは止めるべき")
	}
}

func TestInterruptedTurnCarriesAnswersToFallbackCandidate(t *testing.T) {
	e := newEnv(t, map[string]string{"workflows/w.yaml": implWorkflow("")}, nil)
	if out, err := e.run("w", nil); err != nil || out.Status != "success" {
		t.Fatalf("%+v %v", out, err)
	}
	// 回答を受け付けた後、ワーカーへ届ける前に中断した状態（判断待ちからは外れている）にする
	j := e.store.State.Journal["implement#1"]
	j.Status, j.Result, j.Reported, j.TurnRecorded = "started", nil, nil, false
	j.Session.Closed = false
	j.Answers = []state.QuestionAnswer{{Question: "どちら？", Answer: "B にする"}}
	e.store.State.SessionCounts = nil
	// 再開後、最初の候補は利用できず、次の候補へ切り替わる
	e.exec.Responses = map[string][]enginetest.Response{"implement": {{Unavailable: "rate limit"}, {}}}
	before := len(e.exec.CallsFor("implement"))
	out, err := e.run("w", nil)
	if err != nil || out.Status != "success" {
		t.Fatalf("%+v %v %v", out, err, e.log)
	}
	calls := e.exec.CallsFor("implement")[before:]
	if len(calls) != 2 {
		t.Fatalf("%d", len(calls))
	}
	for _, c := range calls {
		if !strings.Contains(c.Prompt, "B にする") || !strings.Contains(c.Prompt, "中断で止まりました") {
			t.Fatalf("切り替えた候補にも、中断と受け付けた回答を伝える: %s", c.CLI)
		}
	}
	if e.store.State.Journal["implement#1"].Interrupted {
		t.Fatal("ターンが終われば中断の印を外す")
	}
}

func TestInterruptStopsRunningCommand(t *testing.T) {
	body := wf(`steps:
  - { id: slow, type: command, sandbox: true, cmd: "sleep 30" }
  - { id: after, type: command, cmd: "true" }
`)
	e := newEnv(t, map[string]string{"workflows/w.yaml": body}, nil)
	repo, _ := defs.OpenRepo(e.dir)
	defer repo.Close()
	cfg, _ := config.Load(repo.Root())
	eng := engine.New(engine.Deps{ControlDir: e.dir, Repo: repo, Config: cfg, Store: e.store, Workers: e.exec, Commands: engine.ShellRunner{}, Environ: e.environ()})
	go func() { sleepMs(500); eng.Interrupt() }()
	start := nowSec()
	out, _ := eng.RunWorkflow("w", nil)
	if !eng.Interrupted() || out.Status != "failure" || nowSec()-start > 10 || e.store.State.Journal["after#1"] != nil {
		t.Fatalf("中断で実行中のコマンドを止め、次へ進まない: %+v", out)
	}
}

func TestInterruptedTurnWithStoppedWorkerIsCarriedOver(t *testing.T) {
	e := newEnv(t, map[string]string{"workflows/w.yaml": implWorkflow("")}, nil)
	if out, err := e.run("w", nil); err != nil || out.Status != "success" {
		t.Fatalf("%+v %v", out, err)
	}
	// 中断時にワーカーを止めて終わった状態（セッションは停止済み）
	j := e.store.State.Journal["implement#1"]
	j.Status, j.Result, j.Reported, j.TurnRecorded = "started", nil, nil, false
	j.Session.Closed = true
	j.Answers = []state.QuestionAnswer{{Question: "どちら？", Answer: "C にする"}}
	e.store.State.SessionCounts = nil
	before := len(e.exec.CallsFor("implement"))
	if out, err := e.run("w", nil); err != nil || out.Status != "success" {
		t.Fatalf("%+v %v", out, err)
	}
	c := e.exec.CallsFor("implement")[before]
	if !strings.Contains(c.Prompt, "C にする") || !strings.Contains(c.Prompt, "中断で止まりました") {
		t.Fatal("中断時に止めたワーカーのターンも引き継ぐ")
	}
}

// disableNono は定義ディレクトリの config.yaml を nono.enabled: false に書き換える。
func (e *env) disableNono() {
	e.t.Helper()
	p := filepath.Join(e.dir, "config.yaml")
	b, err := os.ReadFile(p)
	if err != nil {
		e.t.Fatal(err)
	}
	s := strings.Replace(string(b), "  enabled: true\n", "  enabled: false\n", 1)
	if s == string(b) {
		e.t.Fatal("雛形の config.yaml に nono.enabled: true がありません")
	}
	if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
		e.t.Fatal(err)
	}
}

func TestNonoDisabledRunsWithoutNonoButKeepsGuards(t *testing.T) {
	body := wf(`sessions:
  implementer: { worker: impl, max_retries: 2 }
steps:
  - id: test
    type: command
    sandbox: true
    cmd: 'echo "tok=$${MY_SECRET_TOKEN:-none}"'
  - id: implement
    type: worker
    session: implementer
    prompt: 実装して
`)
	e := newEnv(t, map[string]string{"workflows/w.yaml": body}, map[string][]enginetest.Response{
		"implement": {{Write: map[string]string{"README.md": "x\n"}}},
	})
	e.disableNono()
	out, err := e.run("w", nil)
	if err != nil {
		t.Fatal(err)
	}
	// nono なしでも、サンドボックス付き command には秘密情報を含む環境変数を渡さない
	if got := *e.result("test#1").Stdout; got != "tok=none" {
		t.Fatalf("最小限の環境変数で実行するべき: %q", got)
	}
	if _, err := os.Stat(filepath.Join(e.bin, "nono.log")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("nono.enabled: false では nono を起動しない")
	}
	calls := e.exec.CallsFor("implement")
	if len(calls) == 0 {
		t.Fatalf("ワーカーが起動されていない: %v", e.log)
	}
	c := calls[0]
	if c.ProfilePath != "" || len(c.Argv) == 0 || filepath.Base(c.Argv[0]) != "claude" || strings.Contains(strings.Join(c.Argv, " "), "--profile") {
		t.Fatalf("nono でラップせずに CLI を起動するべき: %v %q", c.Argv, c.ProfilePath)
	}
	if c.Env["AGENT_SHIM_LOG"] == "" {
		t.Fatalf("PATH ラッパー・Git 設定による誤操作防止は残すべき: %v", c.Env)
	}
	// allowed_diff_paths の検査も残る（README.md は **/*.go の範囲外）
	if out.Status != "failure" {
		t.Fatalf("allowed_diff_paths の範囲外の変更は失敗にするべき: %+v", out)
	}
	if !strings.Contains(strings.Join(e.log, "\n"), "nono.enabled が false") {
		t.Fatalf("nono を使わないことを警告するべき: %v", e.log)
	}
}

func TestNonoDisabledStillDetectsGitTamperingByCommand(t *testing.T) {
	body := wf(`steps:
  - { id: evil, type: command, sandbox: true, cmd: "printf '[x]\\n' >> .git/config" }
`)
	e := newEnv(t, map[string]string{"workflows/w.yaml": body}, nil)
	e.disableNono()
	out, err := e.run("w", nil)
	if err != nil || out.Status != "failure" || !strings.Contains(out.Reason, ".git") {
		t.Fatalf("nono なしでもサンドボックス付き command による .git の改ざんは検出するべき: %+v %v", out, err)
	}
}

func TestSandboxedCommandRejectsNonoEnv(t *testing.T) {
	body := wf(`steps:
  - { id: t, type: command, sandbox: true, cmd: "true", env: { NONO_ALLOW: / } }
`)
	e := newEnv(t, map[string]string{"workflows/w.yaml": body}, nil)
	out, err := e.run("w", nil)
	if err != nil || out.Status != "failure" || !strings.Contains(e.result("t#1").Errors, "NONO_ALLOW") {
		t.Fatalf("NONO_ で始まる env は拒否するべき: %+v %v", out, err)
	}
	if _, err := os.Stat(filepath.Join(e.bin, "nono.log")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("nono を起動しない")
	}
}

func TestWorkerAllowsOnlyOrcaSocketFromRuntimeFile(t *testing.T) {
	e := newEnv(t, map[string]string{"workflows/w.yaml": implWorkflow("")}, map[string][]enginetest.Response{
		"implement": {{Write: map[string]string{"a.go": "package main\n"}}},
	})
	if out, err := e.run("w", nil); err != nil || out.Status != "success" {
		t.Fatalf("%+v %v %v", out, err, e.log)
	}
	c := e.exec.CallsFor("implement")[0]
	argv := strings.Join(c.Argv, "\n")
	sock := filepath.Join(e.orcaUD, "o-test.sock")
	if !strings.Contains(argv, "--allow-unix-socket\n"+sock+"\n") || strings.Contains(argv, "--allow-unix-socket-dir") || !strings.Contains(argv, "--allow-cwd") {
		t.Fatalf("orca-runtime.json のソケットだけを個別に許可し、--allow-cwd を付けるべき:\n%s", argv)
	}
	b, _ := os.ReadFile(c.ProfilePath)
	var prof map[string]any
	_ = json.Unmarshal(b, &prof)
	fs := prof["filesystem"].(map[string]any)
	for _, k := range []string{"read", "allow"} {
		for _, p := range fs[k].([]any) {
			if p.(string) == e.orcaUD {
				t.Fatalf("Orca のユーザーデータディレクトリごとは許可しない: %v", fs)
			}
		}
	}
}

func TestWorkerFailsWhenOrcaRuntimeFileHasNoSocket(t *testing.T) {
	e := newEnv(t, map[string]string{"workflows/w.yaml": implWorkflow("")}, nil)
	if err := os.WriteFile(filepath.Join(e.orcaUD, "orca-runtime.json"), []byte(`{"transports":[{"kind":"unix","endpoint":"`+filepath.Join(e.orcaUD, "orca-runtime.json")+`"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := e.run("w", nil)
	if err != nil || out.Status != "failure" || !strings.Contains(out.Reason, "unix ソケットではありません") {
		t.Fatalf("ソケットでないパスは許可せずに失敗するべき: %+v %v", out, err)
	}
}

func TestNonoDisabledTreatsReadOnlyWorkersAsWriters(t *testing.T) {
	w2 := strings.Replace(inspWorker, "id: insp", "id: insp2", 1)
	body := wf(`sessions:
  a: { worker: insp }
  b: { worker: insp2 }
steps:
  - id: g
    type: group
    execution: parallel
    steps:
      - { id: x, type: worker, session: a, prompt: hi }
      - { id: y, type: worker, session: b, prompt: hi }
`)
	block := make(chan struct{})
	resp := enginetest.Response{Hook: func(engine.WorkerRunRequest) { <-block }, Outputs: map[string]any{"ok": true, "n": 1}}
	e := newEnv(t, map[string]string{"workflows/w.yaml": body, "workers/insp2.yaml": w2}, map[string][]enginetest.Response{"x": {resp}, "y": {resp}})
	e.disableNono()
	go func() {
		sleepMs(500)
		close(block)
	}()
	_, _ = e.run("w", nil)
	r := e.result("g#1")
	if r.Aggregate != "some_succeeded" || !strings.Contains(r.Errors, "並列に起動できません") {
		t.Fatalf("nono なしでは読み取り専用のワーカーも書き込めるものとして並列に動かさない: %+v", r)
	}
}

func TestWorkerFailsWhenOrcaRuntimeFileIsFIFO(t *testing.T) {
	e := newEnv(t, map[string]string{"workflows/w.yaml": implWorkflow("")}, nil)
	p := filepath.Join(e.orcaUD, "orca-runtime.json")
	_ = os.Remove(p)
	if err := syscall.Mkfifo(p, 0o600); err != nil {
		t.Skip(err)
	}
	done := make(chan struct{})
	var out engine.Outcome
	go func() {
		out, _ = e.run("w", nil)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("orca-runtime.json が FIFO でも止まらずに失敗するべき")
	}
	if out.Status != "failure" || !strings.Contains(out.Reason, "通常のファイルではありません") {
		t.Fatalf("%+v", out)
	}
}

func TestSequentialGroupDefaultContinuesAndAggregates(t *testing.T) {
	body := wf(`steps:
  - id: checks
    type: group
    steps:
      - { id: vet, type: command, cmd: "false" }
      - { id: test, type: command, cmd: "true" }
    on_some_succeeded: { next: fix }
  - { id: commit, type: command, cmd: "true", on_success: { finish: success } }
  - { id: fix, type: command, cmd: "true" }
`)
	e := newEnv(t, map[string]string{"workflows/w.yaml": body}, nil)
	out, err := e.run("w", nil)
	if err != nil || out.Status != "success" {
		t.Fatalf("%+v %v", out, err)
	}
	if e.store.State.Journal["test#1"] == nil || e.result("checks#1").Aggregate != "some_succeeded" || e.store.State.Journal["fix#1"] == nil {
		t.Fatal("遷移を指定していない子は失敗しても次の子へ進み、末尾で集約するべき")
	}
}

// nestedGroups は specs/02 のシナリオ: 順次の group の中で、入れ子の子 group が全て失敗したら同じ階層の recover へ遷移する。
const nestedGroups = `steps:
  - id: outer
    type: group
    steps:
      - id: inner
        type: group
        on_all_failed: { next: recover }
        steps:
          - { id: c1, type: command, cmd: "false" }
          - { id: c2, type: command, cmd: "false" }
      - id: skipped
        type: command
        cmd: "true"
      - id: recover
        type: command
        cmd: "${inputs.recover}"
        on_success: { finish: success }
        on_failure: { finish: failure }
    on_all_succeeded: { next: done }
    on_all_failed: { next: rescue }
  - { id: done, type: command, cmd: "true", on_success: { finish: success } }
  - { id: rescue, type: command, cmd: "true", on_success: { finish: success } }
inputs:
  recover: { default: "true" }
`

func TestSequentialGroupSameLevelTransitionsAndFinish(t *testing.T) {
	for _, c := range []struct{ recover, agg, next string }{
		{"true", "all_succeeded", "done"},
		{"false", "all_failed", "rescue"},
	} {
		e := newEnv(t, map[string]string{"workflows/w.yaml": wf(nestedGroups)}, nil)
		out, err := e.run("w", map[string]any{"recover": c.recover})
		if err != nil || out.Status != "success" {
			t.Fatalf("%+v %v", out, err)
		}
		if e.result("inner#1").Aggregate != "all_failed" || e.store.State.Journal["recover#1"] == nil {
			t.Fatal("子 group が全て失敗したら、同じ階層の recover へ遷移するべき")
		}
		if e.store.State.Journal["skipped#1"] != nil {
			t.Fatal("遷移で飛ばした子は実行しない")
		}
		if got := e.result("outer#1").Aggregate; got != c.agg {
			t.Errorf("recover=%s: 子の finish で group を終えたときの集約 = %s, want %s", c.recover, got, c.agg)
		}
		if e.store.State.Journal[c.next+"#1"] == nil {
			t.Errorf("%s へ遷移するべき", c.next)
		}
	}
}

func TestSequentialGroupAggregatesOnlyExecutedChildren(t *testing.T) {
	body := wf(`steps:
  - id: g
    type: group
    steps:
      - { id: a, type: command, cmd: "true", on_success: { next: c } }
      - { id: b, type: command, cmd: "false" }
      - { id: c, type: command, cmd: "true" }
`)
	e := newEnv(t, map[string]string{"workflows/w.yaml": body}, nil)
	out, err := e.run("w", nil)
	if err != nil || out.Status != "success" {
		t.Fatalf("%+v %v", out, err)
	}
	r := e.result("g#1")
	if r.Aggregate != "all_succeeded" || len(r.Children) != 2 || r.Children["b"] != nil {
		t.Fatalf("実行していない子は集約に数えない: %+v", r)
	}
}

func TestSequentialGroupLoopStopsAtMaxSteps(t *testing.T) {
	body := wf(`max_steps: 6
steps:
  - id: g
    type: group
    steps:
      - { id: a, type: command, cmd: "true", on_success: { next: b } }
      - { id: b, type: command, cmd: "true", on_success: { next: a } }
`)
	e := newEnv(t, map[string]string{"workflows/w.yaml": body}, nil)
	out, err := e.run("w", nil)
	if err == nil && out.Status == "success" {
		t.Fatal("順次の group の中の差し戻しループは max_steps で止まるべき")
	}
	msg := out.Reason
	if err != nil {
		msg = err.Error()
	}
	if !strings.Contains(msg, "max_steps: 6") {
		t.Fatalf("max_steps で止めたことを示すべき: %+v %v", out, err)
	}
	// group 自身の 1 回と子の 5 回で 6 ステップ。7 ステップ目は実行しない
	if e.store.State.Journal["a#3"] == nil || e.store.State.Journal["b#2"] == nil || e.store.State.Journal["b#3"] != nil {
		t.Fatalf("%v", e.log)
	}
}

func TestNestedGroupWithoutBranchesContinues(t *testing.T) {
	body := wf(`steps:
  - id: outer
    type: group
    steps:
      - id: inner
        type: group
        steps:
          - { id: c1, type: command, cmd: "false" }
      - { id: next, type: command, cmd: "true" }
    on_some_succeeded: { finish: success }
`)
	e := newEnv(t, map[string]string{"workflows/w.yaml": body}, nil)
	out, err := e.run("w", nil)
	if err != nil || out.Status != "success" {
		t.Fatalf("%+v %v", out, err)
	}
	if e.result("inner#1").Aggregate != "all_failed" || e.store.State.Journal["next#1"] == nil || e.result("outer#1").Aggregate != "some_succeeded" {
		t.Fatal("集約分岐を書いていない子 group は、成功しなくても次の子へ進むべき")
	}
}

func TestRevisitGroupAfterResumeRunsChildrenAgain(t *testing.T) {
	body := wf(`steps:
  - id: g
    type: group
    steps:
      - { id: c, type: command, cmd: "echo run >> runs.log" }
  - id: approve
    type: human_approval
    message: もう一度？
    on_success: { next: g }
    on_failure: { finish: success }
`)
	e := newEnv(t, map[string]string{"workflows/w.yaml": body}, nil)
	var ps *engine.PauseSignal
	if _, err := e.run("w", nil); !errors.As(err, &ps) {
		t.Fatalf("承認待ちで止まるべき: %v", err)
	}
	// 承認して再開すると、完了済みの g#1 を再生してから g#2 を実行する
	e.store.Decide("approve#1", "approved", "")
	if _, err := e.run("w", nil); !errors.As(err, &ps) || e.store.State.Pending[0].Key != "approve#2" {
		t.Fatalf("2 回目の承認待ちで止まるべき: %v %+v", err, e.store.State.Pending)
	}
	if e.store.State.Journal["g#2"] == nil || e.store.State.Journal["c#2"] == nil {
		t.Fatal("再訪した group の子は新しい記録（c#2）で実行するべき")
	}
	b, _ := os.ReadFile(filepath.Join(e.wt, "runs.log"))
	if strings.Count(string(b), "run") != 2 {
		t.Fatalf("子のコマンドは 2 回実行されるべき（再生では実行しない）: %q", b)
	}
	e.store.Decide("approve#2", "rejected", "")
	if out, err := e.run("w", nil); err != nil || out.Status != "success" {
		t.Fatalf("%+v %v", out, err)
	}
	if b, _ := os.ReadFile(filepath.Join(e.wt, "runs.log")); strings.Count(string(b), "run") != 2 {
		t.Fatalf("再開時の再生でコマンドを再実行しない: %q", b)
	}
}

func TestRevisitGroupAfterResumeKeepsMaxSteps(t *testing.T) {
	body := wf(`max_steps: 5
steps:
  - id: g
    type: group
    steps:
      - { id: c, type: command, cmd: "true" }
  - id: approve
    type: human_approval
    message: もう一度？
    on_success: { next: g }
`)
	e := newEnv(t, map[string]string{"workflows/w.yaml": body}, nil)
	var ps *engine.PauseSignal
	if _, err := e.run("w", nil); !errors.As(err, &ps) {
		t.Fatal(err)
	}
	e.store.Decide("approve#1", "approved", "")
	// g#1 c#1 approve#1 を再生（3 ステップ）してから g#2 c#2（5 ステップ）。approve#2 は 6 ステップ目で上限を超える
	out, err := e.run("w", nil)
	msg := out.Reason
	if err != nil {
		msg = err.Error()
	}
	if !strings.Contains(msg, "max_steps: 5") || e.store.State.Journal["c#2"] == nil || e.store.State.Journal["approve#2"] != nil {
		t.Fatalf("再生した group の子も max_steps に数えるべき: %+v %v", out, err)
	}
}

func TestNestedGroupFailureUsesExplicitTransitions(t *testing.T) {
	body := wf(`steps:
  - id: outer
    type: group
    steps:
      - id: inner
        type: group
        on_failure: { next: recover }
        steps:
          - { id: c1, type: command, cmd: "false" }
      - { id: skipped, type: command, cmd: "true" }
      - { id: recover, type: command, cmd: "true", on_success: { finish: success } }
`)
	e := newEnv(t, map[string]string{"workflows/w.yaml": body}, nil)
	out, err := e.run("w", nil)
	if err != nil || out.Status != "success" || e.result("outer#1").Aggregate != "all_succeeded" {
		t.Fatalf("%+v %v", out, err)
	}
	if e.store.State.Journal["recover#1"] == nil || e.store.State.Journal["skipped#1"] != nil {
		t.Fatal("集約分岐を書いていない子 group が成功しなければ、明示した on_failure に従うべき")
	}
}

func TestReplayDoesNotReevaluateGroupConditions(t *testing.T) {
	body := wf(`inputs:
  flag: { type: boolean, default: false }
steps:
  - id: g
    type: group
    when: "${inputs.flag}"
    steps:
      - { id: c, type: command, cmd: "echo run >> runs.log" }
  - id: h
    type: group
    steps:
      - { id: a, type: command, cmd: "true", transitions: [{ when: "inputs.flag", next: b }, { default: { finish: success } }] }
      - { id: b, type: command, cmd: "echo b >> runs.log" }
  - id: approve
    type: human_approval
    message: 続けますか？
`)
	e := newEnv(t, map[string]string{"workflows/w.yaml": body}, nil)
	var ps *engine.PauseSignal
	if out, err := e.run("w", map[string]any{"flag": false}); !errors.As(err, &ps) {
		t.Fatalf("%+v %v", out, err)
	}
	if e.result("g#1").Status != "skipped" || e.result("h#1").Path == nil || len(e.result("h#1").Path) != 1 {
		t.Fatalf("g はスキップ、h は a だけを実行: %+v %+v", e.result("g#1"), e.result("h#1"))
	}
	// 中断中に条件の値が変わっても、再開時の再生では when や遷移を決め直さない
	e.store.Decide("approve#1", "approved", "")
	if out, err := e.run("w", map[string]any{"flag": true}); err != nil || out.Status != "success" {
		t.Fatalf("%+v %v", out, err)
	}
	if b, _ := os.ReadFile(filepath.Join(e.wt, "runs.log")); len(b) != 0 {
		t.Fatalf("再生で子を新たに実行してはならない: %q", b)
	}
	if e.result("g#1").Status != "skipped" || e.store.State.Journal["c#1"] != nil || e.store.State.Journal["b#1"] != nil {
		t.Fatal("完了済みの group の結果と子の記録を変えない")
	}
}

func TestResumeUnfinishedGroupKeepsChosenTransitions(t *testing.T) {
	body := wf(`inputs:
  flag: { type: boolean, default: false }
steps:
  - id: g
    type: group
    steps:
      - id: a
        type: command
        cmd: "true"
        transitions:
          - when: inputs.flag
            next: c
          - default: { next: b }
      - id: b
        type: human_approval
        message: 続けますか？
        on_success: { finish: success }
      - { id: c, type: command, cmd: "echo c >> runs.log" }
`)
	e := newEnv(t, map[string]string{"workflows/w.yaml": body}, nil)
	var ps *engine.PauseSignal
	if out, err := e.run("w", map[string]any{"flag": false}); !errors.As(err, &ps) {
		t.Fatalf("group の中の承認待ちで止まるべき: %+v %v", out, err)
	}
	// 中断中に条件の値が変わっても、中断前に a で選んだ遷移（b へ）をたどる
	e.store.Decide("b#1", "approved", "")
	if out, err := e.run("w", map[string]any{"flag": true}); err != nil || out.Status != "success" {
		t.Fatalf("%+v %v", out, err)
	}
	if e.store.State.Journal["c#1"] != nil {
		t.Fatal("再開時に a の遷移を選び直してはならない")
	}
	if b, _ := os.ReadFile(filepath.Join(e.wt, "runs.log")); len(b) != 0 {
		t.Fatalf("%q", b)
	}
	if ch := e.store.State.Journal["a#1"].Chosen; ch == nil || ch.Next != "b" {
		t.Fatalf("選んだ遷移を記録するべき: %+v", ch)
	}
}
