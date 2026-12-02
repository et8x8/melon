package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/et8x8/melon/internal/config"
	"github.com/et8x8/melon/internal/engine"
	"github.com/et8x8/melon/internal/engine/enginetest"
	"github.com/et8x8/melon/internal/state"
)

type harness struct {
	t       *testing.T
	app     *App
	out     *bytes.Buffer
	errb    *bytes.Buffer
	exec    *enginetest.Executor
	env     map[string]string
	wd      string
	removed []string
	// wtRepo・wtBase は最後に作った worktree の対象リポジトリと基点ブランチ
	wtRepo, wtBase string
}

func newHarness(t *testing.T, responses map[string][]enginetest.Response) *harness {
	h := &harness{t: t, out: &bytes.Buffer{}, errb: &bytes.Buffer{}, exec: enginetest.New(responses), env: map[string]string{}}
	bin := enginetest.FakeBin(t, nil)
	var environ []string
	for _, kv := range enginetest.Environ(bin) {
		if !strings.HasPrefix(kv, "HOME=") {
			environ = append(environ, kv)
		}
	}
	environ = append(environ, "HOME="+t.TempDir(), "ORCA_USER_DATA_PATH="+enginetest.FakeOrcaUserData(t))
	h.wd = t.TempDir()
	h.app = &App{Stdout: h.out, Stderr: h.errb, Stdin: strings.NewReader(""), Environ: environ,
		Getenv: func(k string) string { return h.env[k] }, Getwd: func() (string, error) { return h.wd, nil },
		Executable:  func() (string, error) { return "/usr/bin/true", nil },
		newExecutor: func(*config.Config, *state.Store, []string) engine.WorkerExecutor { return h.exec },
		newWorktree: func(_ *config.Config, repo, name, base, _ string) (string, *state.WorktreeIdentity, error) {
			h.wtRepo, h.wtBase = repo, base
			return repo, &state.WorktreeIdentity{InstanceID: "inst-1", Key: "key-1"}, nil
		},
	}
	h.app.worktreeOps = &worktreeOps{
		identity: func(string) (string, string) { return "inst-1", "key-1" },
		remove:   func(k string) error { h.removed = append(h.removed, k); return nil },
	}
	return h
}

func (h *harness) run(args ...string) int {
	h.out.Reset()
	h.errb.Reset()
	h.app.dirFlag = ""
	return h.app.Execute(args)
}

func (h *harness) json() map[string]any {
	var m map[string]any
	if err := json.Unmarshal(h.out.Bytes(), &m); err != nil {
		h.t.Fatalf("JSON ではありません: %v\n%s\n%s", err, h.out, h.errb)
	}
	return m
}

func TestInitInNonGitDirAndValidate(t *testing.T) {
	h := newHarness(t, nil)
	dir := filepath.Join(t.TempDir(), "work-dir")
	if code := h.run("init", dir); code != 0 {
		t.Fatalf("init: %d %s", code, h.errb)
	}
	for _, f := range []string{"AGENTS.md", "CLAUDE.md", "config.yaml", "workflows", "steps", "workers", "agents", "prompts", "knowledge/raw"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Errorf("%s が生成されていません", f)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
		t.Fatal("Git リポジトリにしない")
	}
	ignore, _ := os.ReadFile(filepath.Join(dir, ".gitignore"))
	for _, line := range []string{".state/", "config.local.yaml"} {
		if !strings.Contains("\n"+string(ignore)+"\n", "\n"+line+"\n") {
			t.Errorf(".gitignore に %s がありません:\n%s", line, ignore)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "config.local.yaml")); err == nil {
		t.Fatal("config.local.yaml は init で作らない（司令塔が初回の対話で作る）")
	}
	// 利用者ごとのローカル設定があっても、定義の検証には影響しない
	enginetest.Write(t, dir, "config.local.yaml", "git:\n  auto_commit: true\n  auto_push: false\n  confirmed: true\n")
	if code := h.run("validate", "--dir", dir); code != 0 {
		t.Fatalf("validate: %d %s %s", code, h.out, h.errb)
	}
	if code := h.run("init", dir); code != ExitUsage {
		t.Fatal("初期化済みのディレクトリは断る")
	}
}

func TestDirResolutionAndCatalog(t *testing.T) {
	h := newHarness(t, nil)
	flagDir, envDir := filepath.Join(t.TempDir(), "flag"), filepath.Join(t.TempDir(), "env")
	h.run("init", flagDir)
	h.run("init", envDir)
	enginetest.Write(t, flagDir, "workers/only-flag.yaml", "---\nid: only-flag\nkind: worker\ndescription: フラグ側\n---\nagent: {cli: claude}\nsandbox: {read_allow: [SECRET_BODY]}\n")
	h.env["YESAND_DIR"] = envDir
	if h.run("catalog", "--dir", flagDir, "--format", "json"); !strings.Contains(h.out.String(), "only-flag") {
		t.Fatal("--dir が優先されるべき")
	}
	if strings.Contains(h.out.String(), "SECRET_BODY") || strings.Contains(h.out.String(), "sandbox") {
		t.Fatal("第 2 ドキュメント（本体）は出力しない")
	}
	if h.run("catalog", "--format", "json"); strings.Contains(h.out.String(), "only-flag") || !strings.Contains(h.out.String(), "feature-pr") {
		t.Fatal("--dir がなければ YESAND_DIR")
	}
	delete(h.env, "YESAND_DIR")
	h.wd = flagDir
	if h.run("catalog"); !strings.Contains(h.out.String(), "only-flag") {
		t.Fatal("どちらもなければカレントディレクトリ")
	}
}

const approvalWorkflow = `---
id: appr
kind: workflow
description: x
---
sessions:
  insp: { worker: cl }
workspace:
  project: app
steps:
  - id: inspect
    type: worker
    session: insp
    prompt: 確認して
  - id: approve
    type: human_approval
    message: 続けますか？
  - id: done
    type: command
    cmd: "true"
`

const clWorker = `---
id: cl
kind: worker
description: x
---
agent: { cli: claude }
prompts: [prompts/common.md]
sandbox: { write_allow: [] }
allowed_diff_paths: []
`

// fakeOrcaScript は引数を $0.log に記録し、$0.json の内容（orca repo list の応答）を返す偽の orca。
const fakeOrcaScript = `#!/bin/sh
printf '%s\n' "$*" >> "$0.log"
cat "$0.json"
`

// appRepoID は setupProject が Orca に登録する対象プロジェクトの ID。
const appRepoID = "11111111-2222-3333-4444-555555555555"

// gitRepo は Orca の repo list の Git リポジトリ 1 件。
func gitRepo(id, name, key, path string) map[string]any {
	r := map[string]any{"id": id, "displayName": name, "path": path, "kind": "git"}
	if key != "" {
		r["gitRemoteIdentity"] = map[string]any{"canonicalKey": key, "remoteName": "origin"}
	}
	return r
}

// fakeOrca は偽の orca を置き、dir の config.yaml の orca.command をそれに向ける（実際の Orca を呼ばないため）。
// 戻り値は orca の呼び出しの記録ファイル。
func fakeOrca(t *testing.T, dir string, repos ...map[string]any) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "orca")
	if err := os.WriteFile(bin, []byte(fakeOrcaScript), 0o755); err != nil {
		t.Fatal(err)
	}
	setFakeOrcaRepos(t, bin, repos...)
	cfg := filepath.Join(dir, "config.yaml")
	b, err := os.ReadFile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	old := "orca:\n  # orca CLI の実行ファイル（空なら環境変数 ORCA_CLI_COMMAND → Linux では orca-ide → orca の順に使う）\n  command: \"\"\n"
	if !strings.Contains(string(b), old) {
		t.Fatal("config.yaml の orca.command を置き換えられません")
	}
	enginetest.Write(t, dir, "config.yaml", strings.Replace(string(b), old, "orca:\n  command: \""+bin+"\"\n", 1))
	return bin + ".log"
}

func setFakeOrcaRepos(t *testing.T, bin string, repos ...map[string]any) {
	t.Helper()
	if repos == nil {
		repos = []map[string]any{}
	}
	b, _ := json.Marshal(map[string]any{"ok": true, "result": map[string]any{"repos": repos}})
	if err := os.WriteFile(bin+".json", b, 0o644); err != nil {
		t.Fatal(err)
	}
}

func setupProject(t *testing.T, h *harness) (string, string) {
	dir := filepath.Join(t.TempDir(), "defs")
	h.run("init", dir)
	enginetest.Write(t, dir, "workflows/appr.yaml", approvalWorkflow)
	enginetest.Write(t, dir, "workers/cl.yaml", clWorker)
	repo := enginetest.GitRepo(t, map[string]string{"main.go": "package main\n"})
	fakeOrca(t, dir, gitRepo(appRepoID, "app", "example.com/app", repo))
	return dir, repo
}

func TestSnapshotFreezeResumeContinueAndClose(t *testing.T) {
	resp := enginetest.Response{Outputs: map[string]any{"no_duplicate_logic": true, "matching_function_count": 1, "summary": "ok"}}
	h := newHarness(t, map[string][]enginetest.Response{"inspect": {resp}})
	dir, _ := setupProject(t, h)
	if code := h.run("run", "appr", "--dir", dir); code != ExitWaiting {
		t.Fatalf("承認待ちは終了コード 3: %d %s", code, h.errb)
	}
	runID := h.json()["run_id"].(string)
	snap := filepath.Join(dir, ".state", "runs", runID, "definition-snapshot")
	for _, f := range []string{"config.yaml", "workflows/appr.yaml", "workers/cl.yaml", "prompts/common.md"} {
		if _, err := os.Stat(filepath.Join(snap, f)); err != nil {
			t.Fatalf("スナップショットに %s がありません", f)
		}
	}
	if _, err := os.Stat(filepath.Join(snap, "workflows/feature-pr.yaml")); err == nil {
		t.Fatal("依存しない定義は凍結しない")
	}
	// 一時停止中に定義を壊しても、再開はスナップショットを使う
	enginetest.Write(t, dir, "workflows/appr.yaml", "broken: [")
	enginetest.Write(t, dir, "workers/cl.yaml", "broken: [")
	if code := h.run("run", "--resume", runID, "--approve", "approve", "--dir", dir); code != 0 {
		t.Fatalf("省略形のキーで承認して再開: %d %s %s", code, h.out, h.errb)
	}
	if h.json()["status"] != "succeeded" {
		t.Fatal(h.out.String())
	}
	enginetest.Write(t, dir, "workflows/appr.yaml", approvalWorkflow)
	enginetest.Write(t, dir, "workflows/next.yaml", `---
id: next
kind: workflow
description: x
---
sessions:
  insp: { worker: cl }
steps:
  - { id: again, type: worker, session: insp, prompt: もう一度 }
`)
	enginetest.Write(t, dir, "workers/cl.yaml", clWorker)
	if code := h.run("run", "next", "--continue-from", runID, "--dir", dir); code != 0 {
		t.Fatalf("継続実行: %d %s", code, h.errb)
	}
	next := h.json()
	first := h.exec.CallsFor("inspect")[0]
	again := h.exec.CallsFor("again")[0]
	if id := argAfter(first.Argv, "--session-id"); id == "" || !again.Resumed || argAfter(again.Argv, "--resume") != id {
		t.Fatalf("継続実行は同じ CLI セッション ID で会話を再開するべき: %v / %v", first.Argv, again.Argv)
	}
	st, _ := state.Load(dir, next["run_id"].(string))
	if st.State.Worktree != next["worktree"] || st.State.ContinuedFrom != runID {
		t.Fatal("worktree を作り直さず引き継ぐべき")
	}
	// close: 識別子が一致しなければ削除しない
	h.app.worktreeOps.identity = func(string) (string, string) { return "other", "x" }
	if code := h.run("close", runID, "--dir", dir); code != ExitFailure || len(h.removed) != 0 {
		t.Fatalf("別の worktree は消さない: %d %s", code, h.errb)
	}
	h.app.worktreeOps.identity = func(string) (string, string) { return "inst-1", "key-1" }
	if code := h.run("close", runID, "--dir", dir); code != 0 || len(h.removed) != 1 || h.removed[0] != "key-1" {
		t.Fatalf("識別子が一致すれば削除: %d %v %s", code, h.removed, h.errb)
	}
	if code := h.run("run", "next", "--continue-from", runID, "--dir", dir); code != ExitUsage {
		t.Fatal("片付け済みのチェーンは引き継げない")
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

func TestRejectAndRender(t *testing.T) {
	resp := enginetest.Response{Outputs: map[string]any{"no_duplicate_logic": true, "matching_function_count": 1, "summary": "ok"}}
	h := newHarness(t, map[string][]enginetest.Response{"inspect": {resp}})
	dir, _ := setupProject(t, h)
	h.run("run", "appr", "--dir", dir)
	runID := h.json()["run_id"].(string)
	if code := h.run("run", "--resume", runID, "--reject", "approve#1", "--comment", "だめ", "--dir", dir); code != ExitFailure {
		t.Fatalf("却下は on_failure（既定は失敗終了）: %d", code)
	}
	if code := h.run("run", "--resume", runID, "--approve", "nope", "--dir", dir); code != ExitUsage {
		t.Fatal("終了済みの実行は再開できない")
	}
	out := filepath.Join(t.TempDir(), "flow.html")
	if code := h.run("render", "feature-pr", "--input", "project=my-app", "--out", out, "--dir", dir); code != 0 {
		t.Fatal(h.errb.String())
	}
	b, _ := os.ReadFile(out)
	for _, s := range []string{"<h2>セッション</h2>", "implementer", "my-app", "差し戻し", "入れ子"} {
		if !strings.Contains(string(b), s) {
			t.Errorf("HTML に %q がありません", s)
		}
	}
}

func TestQuestionAnswerAndKnowledge(t *testing.T) {
	resp := enginetest.Response{Question: "どちらにしますか", Learnings: "非自明な学び", Outputs: map[string]any{"no_duplicate_logic": true, "matching_function_count": 1, "summary": "ok"}}
	h := newHarness(t, map[string][]enginetest.Response{"inspect": {resp}})
	dir, _ := setupProject(t, h)
	done := make(chan int)
	go func() {
		app := *h.app
		app.Stdout, app.Stderr = &bytes.Buffer{}, &bytes.Buffer{}
		done <- app.Execute([]string{"run", "appr", "--dir", dir})
	}()
	// 質問が判断待ちに出るまで待ち、--answer で回答する
	var runID string
	for i := 0; i < 200 && runID == ""; i++ {
		for _, r := range state.List(dir) {
			if len(r.Pending) > 0 && r.Pending[0].Kind == "question" {
				runID = r.RunID
			}
		}
		if runID == "" {
			sleep()
		}
	}
	if runID == "" {
		t.Fatal("質問が判断待ちに出ません")
	}
	h2 := newHarness(t, nil)
	if code := h2.run("run", "--resume", runID, "--answer", "inspect=A にします", "--dir", dir); code != 0 {
		t.Fatalf("回答: %s", h2.errb)
	}
	if code := <-done; code != ExitWaiting {
		t.Fatalf("回答後に承認待ちまで進む: %d", code)
	}
	if c := h.exec.CallsFor("inspect")[0]; c.Answer != "A にします" {
		t.Fatalf("回答がワーカーへ届くべき: %q", c.Answer)
	}
	if st, _ := state.Load(dir, runID); len(st.State.Journal["inspect#1"].Answers) != 1 || len(st.State.Pending) != 1 {
		t.Fatal("判断待ちから外すのと同時に、受け付けた回答をターンの記録に残す")
	}
	if h.run("knowledge", "status", "--json", "--dir", dir); h.json()["raw"] != float64(1) {
		t.Fatalf("学びが knowledge/raw/ に取り込まれるべき: %s", h.out)
	}
}

func TestUnknownProjectIsUsageError(t *testing.T) {
	h := newHarness(t, nil)
	dir := filepath.Join(t.TempDir(), "d")
	h.run("init", dir)
	fakeOrca(t, dir)
	code := h.run("run", "feature-pr", "--input", "project=none", "--input", "task_spec=x", "--input", "pr_title=t", "--dir", dir)
	if code != ExitUsage || !strings.Contains(h.errb.String(), "Orca に登録されていません") {
		t.Fatalf("%d %s", code, h.errb)
	}
	var ue *UsageError
	_ = errors.As(nil, &ue)
}

func sleep() { time.Sleep(20 * time.Millisecond) }

func TestResumeUsesFrozenConfigAndExclusiveDecisions(t *testing.T) {
	resp := enginetest.Response{Outputs: map[string]any{}}
	h := newHarness(t, map[string][]enginetest.Response{"inspect": {resp}})
	dir, _ := setupProject(t, h)
	h.run("run", "appr", "--dir", dir)
	runID := h.json()["run_id"].(string)
	// 一時停止中に現行の config.yaml を非対応の版にしても、再開は凍結した設定で行う
	cfg, _ := os.ReadFile(filepath.Join(dir, "config.yaml"))
	enginetest.Write(t, dir, "config.yaml", strings.Replace(string(cfg), "schema_version: 1", "schema_version: 2", 1))
	if code := h.run("run", "--resume", runID, "--approve", "approve", "--reject", "approve", "--dir", dir); code != ExitUsage {
		t.Fatalf("--approve と --reject の同時指定は使い方の誤り: %d", code)
	}
	st, _ := state.Load(dir, runID)
	if len(st.State.Decisions) != 0 {
		t.Fatal("使い方の誤りでは判断を記録しない")
	}
	if code := h.run("run", "--resume", runID, "--approve", "approve", "--dir", dir); code != 0 {
		t.Fatalf("凍結した設定で再開できるべき: %d %s", code, h.errb)
	}
	if code := h.run("status", "--dir"); code != ExitUsage {
		t.Fatalf("フラグの値がなければ終了コード 2: %d", code)
	}
}

// TestBundledImplementGoEndToEnd は、本物の yesand バイナリで同梱の implement-go を最後（取り込み・head）まで実行する。
func TestBundledImplementGoEndToEnd(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go がありません")
	}
	bin := filepath.Join(t.TempDir(), "yesand")
	build := exec.Command("go", "build", "-o", bin, "./cmd/yesand")
	build.Dir = repoRoot(t)
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	h := newHarness(t, map[string][]enginetest.Response{
		"implement": {{Write: map[string]string{"main.go": "package main\n\nfunc main()   {}\n\nfunc Add(a, b int) int { return a + b }\n"}}},
	})
	h.app.Executable = func() (string, error) { return bin, nil }
	// commit-tree が使う利用者の Git 設定（サンドボックスへは HOME/.gitconfig の読み取りだけを許可する）
	for _, kv := range h.app.Environ {
		if strings.HasPrefix(kv, "HOME=") {
			enginetest.Write(t, strings.TrimPrefix(kv, "HOME="), ".gitconfig", "[user]\n\tname = t\n\temail = t@example.invalid\n")
		}
	}
	dir := filepath.Join(t.TempDir(), "defs")
	h.run("init", dir)
	enginetest.Write(t, dir, "workflows/impl.yaml", `---
id: impl
kind: workflow
description: x
---
sessions:
  implementer: { worker: go-programmer, max_retries: 2 }
workspace:
  project: app
outputs:
  commit_sha: "${steps.implement.outputs.commit_sha}"
steps:
  - id: implement
    type: step
    uses: steps/implement-go
    with:
      task_spec: Add を追加して
      commit_message: Add を追加
`)
	repo := enginetest.GitRepo(t, map[string]string{"go.mod": "module example.com/x\n\ngo 1.21\n", "main.go": "package main\n\nfunc main() {}\n"})
	fakeOrca(t, dir, gitRepo(appRepoID, "app", "", repo))
	if code := h.run("run", "impl", "--dir", dir); code != 0 {
		t.Fatalf("implement-go を最後まで実行できるべき: %d\n%s\n%s", code, h.out, h.errb)
	}
	sha := h.json()["outputs"].(map[string]any)["commit_sha"].(string)
	if head := enginetest.Git(t, repo, "rev-parse", "HEAD"); head != sha {
		t.Fatalf("取り込んだコミットが HEAD になるべき: %s != %s", head, sha)
	}
	if got := enginetest.Git(t, repo, "show", "HEAD:main.go"); !strings.Contains(got, "func main() {}") {
		t.Fatalf("gofmt で整形した内容がコミットされるべき:\n%s", got)
	}
	if msg := enginetest.Git(t, repo, "log", "-1", "--format=%s"); msg != "Add を追加" {
		t.Fatalf("コミットメッセージ: %s", msg)
	}
}

func repoRoot(t *testing.T) string {
	wd, _ := os.Getwd()
	for d := wd; d != "/"; d = filepath.Dir(d) {
		if _, err := os.Stat(filepath.Join(d, "go.mod")); err == nil {
			return d
		}
	}
	t.Fatal("go.mod が見つかりません")
	return ""
}

func TestSigintMarksInterruptedAndResumes(t *testing.T) {
	h := newHarness(t, nil)
	dir := filepath.Join(t.TempDir(), "d")
	h.run("init", dir)
	marker := filepath.Join(t.TempDir(), "m")
	enginetest.Write(t, dir, "workflows/slow.yaml", `---
id: slow
kind: workflow
description: x
---
steps:
  - id: wait
    type: command
    cmd: "if [ -f `+marker+` ]; then true; else touch `+marker+`; sleep 30; fi"
`)
	wt := enginetest.GitRepo(t, nil)
	done := make(chan int, 1)
	go func() {
		app := *h.app
		app.Stdout, app.Stderr = &bytes.Buffer{}, &bytes.Buffer{}
		done <- app.Execute([]string{"run", "slow", "--worktree", wt, "--dir", dir})
	}()
	for i := 0; i < 200; i++ {
		if _, err := os.Stat(marker); err == nil {
			break
		}
		sleep()
	}
	sleep()
	// 実行中は yesand がシグナルを受け取るので、テストのプロセスは終わらない
	_ = syscall.Kill(os.Getpid(), syscall.SIGINT)
	var code int
	select {
	case code = <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("中断が戻らない")
	}
	runs := state.List(dir)
	if code != 130 || len(runs) != 1 || runs[0].Status != "interrupted" {
		t.Fatalf("中断は interrupted として保存し、終了コード 130: %d %+v", code, runs)
	}
	if code := h.run("run", "--resume", runs[0].RunID, "--dir", dir); code != 0 {
		t.Fatalf("中断した実行を再開できる: %d %s", code, h.errb)
	}
}
