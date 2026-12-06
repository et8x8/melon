package clisessions

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/et8x8/melon/internal/config"
)

func TestContextUsagePercent(t *testing.T) {
	dir := t.TempDir()
	id := "0b7e1c3a-1111-4222-8333-444455556666"
	a := &config.CLIAdapter{SessionLog: "claude-jsonl", ContextWindows: map[string]float64{"claude-*": 200000}}
	if _, ok := ContextUsagePercent(a, dir, id); ok {
		t.Fatal("記録がなければ求められない（null）")
	}
	p := filepath.Join(dir, "projects", "w")
	_ = os.MkdirAll(p, 0o700)
	log := `{"message":{"model":"claude-x","usage":{"input_tokens":100000,"output_tokens":40000}}}` + "\n" + "{broken\n"
	_ = os.WriteFile(filepath.Join(p, id+".jsonl"), []byte(log), 0o600)
	if v, ok := ContextUsagePercent(a, dir, id); !ok || v != 70 {
		t.Fatalf("近似使用率: %v %v", v, ok)
	}
	if !SessionExists("claude-jsonl", dir, id) {
		t.Fatal("会話の記録を照合できるべき")
	}
	// codex の rollout
	c := &config.CLIAdapter{SessionLog: "codex-rollout"}
	d := filepath.Join(dir, "codex", "sessions", "2026", "01", "02")
	_ = os.MkdirAll(d, 0o700)
	cid := "0b7e1c3a-aaaa-4bbb-8ccc-ddddeeeeffff"
	_ = os.WriteFile(filepath.Join(d, "rollout-2026-01-02T00-00-00-"+cid+".jsonl"),
		[]byte(`{"type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"total_tokens":2500},"model_context_window":10000}}}`+"\n"), 0o600)
	if v, ok := ContextUsagePercent(c, filepath.Join(dir, "codex"), cid); !ok || v != 25 {
		t.Fatalf("codex: %v %v", v, ok)
	}
	ids, ok := ListSessionIDs("codex-rollout", filepath.Join(dir, "codex"))
	if !ok || len(ids) != 1 || ids[0] != cid {
		t.Fatalf("%v", ids)
	}
}
