package engine

import (
	"testing"

	"github.com/et8x8/melon/internal/defs"
	"github.com/et8x8/melon/internal/state"
)

// TestReplayGroupCountsRetriesLikeExecution は、完了済みの group を再生するとき、再利用ステップへの差し戻しを
// 実行時と同じ条件（明示した next で再び入ったときだけ）で数えることを確かめる。
func TestReplayGroupCountsRetriesLikeExecution(t *testing.T) {
	done := func(next string) *state.JournalEntry {
		j := &state.JournalEntry{Status: "done", Result: &state.StepResult{Status: "success"}}
		j.Chosen = &state.Transition{Next: next}
		return j
	}
	s := &defs.Step{ID: "s", Type: "step"}
	u := &defs.Step{ID: "u", Type: "command"}
	g := &defs.Step{ID: "g", Type: "group", Steps: []*defs.Step{s, u}}
	st := &state.RunState{Journal: map[string]*state.JournalEntry{
		// 1 回目の g: s → u → (next s) → s → u
		"s#1": done(""), "u#1": done("s"), "s#2": done(""), "u#2": done(""),
		// 2 回目の g（g を再び訪れた。s へは next ではなく先頭の子として入った）: s → u
		"s#3": done(""), "u#3": done(""),
	}}
	e := &Engine{d: Deps{Store: &state.Store{State: st}}}
	sc := &scope{entryCounts: map[string]int{}, retryCounts: map[string]int{}, results: map[string]*state.StepResult{}, lastKeys: map[string]string{}, maxSteps: 100}
	if err := e.replayGroup(sc, g, &state.StepResult{Path: []string{"s", "u", "s", "u"}}); err != nil {
		t.Fatal(err)
	}
	if err := e.replayGroup(sc, g, &state.StepResult{Path: []string{"s", "u"}}); err != nil {
		t.Fatal(err)
	}
	if sc.retryCounts["s"] != 1 || sc.entryCounts["s"] != 3 || sc.entryCounts["u"] != 3 || sc.stepCount != 6 {
		t.Fatalf("差し戻しは u#1 の next s の 1 回だけ数えるべき: retries=%v entries=%v steps=%d", sc.retryCounts, sc.entryCounts, sc.stepCount)
	}
	if sc.lastKeys["s"] != "s#3" || sc.results["u"] == nil {
		t.Fatalf("%v", sc.lastKeys)
	}
}
