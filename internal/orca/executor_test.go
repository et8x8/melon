package orca

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/et8x8/melon/internal/config"
	"github.com/et8x8/melon/internal/engine"
	"github.com/et8x8/melon/internal/launch"
	"github.com/et8x8/melon/internal/state"
	"github.com/et8x8/melon/templates"
)

// fakeOrca は呼び出しを記録し、決まった応答を返す偽の orca CLI。check の応答は $DIR/check.json を返す。
const fakeOrca = `#!/bin/sh
DIR=$(dirname "$0")
echo "$*" >> "$DIR/calls.log"
case "$1 $2" in
  "orchestration run-create") echo '{"ok":true,"result":{"run":{"id":"run_1"}}}' ;;
  "terminal create") echo '{"ok":true,"result":{"terminal":{"handle":"term-1"}}}' ;;
  "terminal wait") echo '{"ok":true,"result":{"wait":{"satisfied":true}}}' ;;
  "orchestration worker-start") echo '{"ok":true,"result":{"dispatchId":"d1","taskId":"t1"}}' ;;
  "orchestration check") cat "$DIR/check.json" ;;
  "orchestration reply") echo '{"ok":true,"result":{}}' ;;
  "orchestration worker-abandon") echo '{"ok":true,"result":{}}' ;;
  "terminal list")
    if [ -f "$DIR/closed" ]; then echo '{"ok":true,"result":{"terminals":[]}}'; else echo '{"ok":true,"result":{"terminals":[{"handle":"term-1"}]}}'; fi ;;
  "terminal close") touch "$DIR/closed"; echo '{"ok":true,"result":{"close":{"ptyKilled":true}}}' ;;
  *) echo '{"ok":false,"error":{"message":"unknown"}}'; exit 1 ;;
esac
`

func setup(t *testing.T, check string) (*Executor, *state.Store, string) {
	t.Helper()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "orca"), []byte(fakeOrca), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(bin, "check.json"), []byte(check), 0o644)
	_ = os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\n"), 0o755)
	b, _ := templates.Init.ReadFile(templates.InitRoot + "/config.yaml")
	cfg, err := config.Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Orca.Command = filepath.Join(bin, "orca")
	cfg.Orca.CheckWaitMS = 10
	root := t.TempDir()
	store, err := state.NewStore(root, &state.RunState{RunID: "r1", WorkflowID: "w"})
	if err != nil {
		t.Fatal(err)
	}
	environ := []string{"PATH=" + bin + ":/usr/bin:/bin"}
	return NewExecutor(cfg, store, environ), store, bin
}

func request(t *testing.T, started *state.WorkerSession) engine.WorkerRunRequest {
	dir := t.TempDir()
	return engine.WorkerRunRequest{Key: "a#1", StepID: "a", OutputDir: dir, RuntimeDir: dir, Timeout: 10 * time.Second,
		Plan:       &launch.Plan{WorkerID: "w", CLI: "claude", CLICommand: "claude", Worktree: dir, Argv: []string{"/usr/bin/true"}, ShellCommand: "true", Spec: "task"},
		OnStarted:  func(s *state.WorkerSession) { *started = *s },
		OnQuestion: func(q engine.Question) (string, error) { return "回答", nil },
	}
}

func TestWorkerDoneCompletesAndReleases(t *testing.T) {
	check := `{"ok":true,"result":{"messages":[
	  {"id":"m0","type":"worker_done","from":"term-other","payload":{"dispatchId":"d1","taskId":"t1","outcome":"failed"}},
	  {"id":"m1","type":"worker_done","from":"term-1","body":"完了","payload":{"dispatchId":"d1","taskId":"t1","outcome":"succeeded"}}
	]}}`
	x, store, bin := setup(t, check)
	var started state.WorkerSession
	out, err := x.Run(request(t, &started))
	if err != nil {
		t.Fatal(err)
	}
	if out.Status != "success" || out.Summary != "完了" || started.DispatchID != "d1" || started.TerminalHandle != "term-1" {
		t.Fatalf("送信元が自分のターミナルの worker_done だけを受け取るべき: %+v %+v", out, started)
	}
	if len(store.State.LaunchingTerminals) != 0 || store.State.OrcaRunID != "run_1" {
		t.Fatalf("起動途中の記録は外し、Run ID を記録する: %+v", store.State)
	}
	if !x.Release(out.Session) {
		t.Fatal("ターミナルが一覧から消えたことを確かめて停止とするべき")
	}
	calls, _ := os.ReadFile(filepath.Join(bin, "calls.log"))
	for _, want := range []string{"--environment local --json", "worker-start --run run_1", "--keep-open", "terminal close --terminal term-1"} {
		if !strings.Contains(string(calls), want) {
			t.Errorf("呼び出し %q がありません:\n%s", want, calls)
		}
	}
}

func TestEscalationAndQuestion(t *testing.T) {
	check := `{"ok":true,"result":{"messages":[
	  {"id":"m2","type":"escalation","from":"term-1","body":"{\"domains\":[\"x.example\"]}","payload":{"dispatchId":"d1","taskId":"t1"}},
	  {"id":"m1","type":"question","from":"term-1","body":"どちら？","payload":{"dispatchId":"d1","taskId":"t1"}}
	]}}`
	x, _, bin := setup(t, check)
	var started state.WorkerSession
	req := request(t, &started)
	out, err := x.Run(req)
	if err != nil {
		t.Fatal(err)
	}
	if out.Escalation == nil || !strings.Contains(*out.Escalation, "x.example") {
		t.Fatalf("ワーカーの escalation を返すべき: %+v", out)
	}
	calls, _ := os.ReadFile(filepath.Join(bin, "calls.log"))
	if !strings.Contains(string(calls), "orchestration reply --id m1") {
		t.Fatalf("質問に reply で回答するべき:\n%s", calls)
	}
	if _, err := os.Stat(deliveredFile(req.RuntimeDir, "m1")); err != nil {
		t.Fatal("回答を届けた印を残すべき")
	}
}

func TestMissingCLIIsUnavailable(t *testing.T) {
	x, _, _ := setup(t, `{"ok":true,"result":{"messages":[]}}`)
	var started state.WorkerSession
	req := request(t, &started)
	req.Plan.CLICommand = "no-such-cli"
	out, err := x.Run(req)
	if err != nil || !strings.Contains(out.Unavailable, "no-such-cli") {
		t.Fatalf("CLI がなければ次の候補へ: %+v %v", out, err)
	}
}

func TestCallRequiresOkTrue(t *testing.T) {
	x, _, _ := setup(t, `{"ok":true}`)
	if _, err := x.client.Call([]string{"unknown", "cmd"}, CallOptions{}); err == nil {
		t.Fatal("ok: true 以外は失敗")
	}
	if m := MatchUnavailablePattern([]string{"Error: 429 Too Many Requests"}, []string{`\b429\b`}); m == "" {
		t.Fatal("利用不可パターン")
	}
}

func TestCreateWorktreeRequiresResultWorktreePath(t *testing.T) {
	bin := t.TempDir()
	repo := t.TempDir()
	script := "#!/bin/sh\necho '{\"ok\":true,\"result\":{\"repo\":{\"path\":\"" + repo + "\"}}}'\n"
	_ = os.WriteFile(filepath.Join(bin, "orca"), []byte(script), 0o755)
	c := &Client{Cmd: filepath.Join(bin, "orca"), Environment: "local"}
	if _, err := CreateWorktree(c, repo, "n", "", ""); err == nil {
		t.Fatal("result.worktree.path がなければ、応答の他の場所のパスを使わずに失敗する")
	}
	wt := t.TempDir()
	script = "#!/bin/sh\necho '{\"ok\":true,\"result\":{\"worktree\":{\"path\":\"" + wt + "\"}}}'\n"
	_ = os.WriteFile(filepath.Join(bin, "orca"), []byte(script), 0o755)
	if got, err := CreateWorktree(c, repo, "n", "", ""); err != nil || got != wt {
		t.Fatalf("%q %v", got, err)
	}
}
