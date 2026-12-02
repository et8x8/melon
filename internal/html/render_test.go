package html

import (
	"regexp"
	"strings"
	"testing"

	"github.com/et8x8/melon/internal/defs"
)

var tagRE = regexp.MustCompile(`<[^>]+>`)

// rowsOf は遷移の表を「条件: 遷移先」の行に直す（タグを除く）。
func rowsOf(h string) []string {
	var out []string
	for _, tr := range strings.Split(h, "<tr>")[1:] {
		cells := strings.SplitN(tr, "</th>", 2)
		out = append(out, strings.TrimSpace(tagRE.ReplaceAllString(cells[0], ""))+": "+strings.TrimSpace(tagRE.ReplaceAllString(cells[1], "")))
	}
	return out
}

func table(n *defs.Step, order ...string) []string {
	return rowsOf(transitionsHTML(n, order, "", topFallback(n, order, "")))
}

func eq(t *testing.T, name string, got []string, want ...string) {
	t.Helper()
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("%s:\n got:\n  %s\n want:\n  %s", name, strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}

func TestTransitionsShowOmittedDefaults(t *testing.T) {
	order := []string{"a", "b", "c"}
	eq(t, "指定なし（途中）", table(&defs.Step{ID: "a", Type: "command"}, order...),
		"成功: → b （既定）", "失敗: 失敗終了 （既定）")
	eq(t, "指定なし（末尾）", table(&defs.Step{ID: "c", Type: "command"}, order...),
		"成功: 成功終了 （既定）", "失敗: 失敗終了 （既定）")
	eq(t, "on_success だけ", table(&defs.Step{ID: "a", Type: "command", OnSuccess: &defs.Action{Next: "c"}}, order...),
		"成功: → c", "失敗: 失敗終了 （既定）")
	eq(t, "on_failure だけ", table(&defs.Step{ID: "b", Type: "command", OnFailure: &defs.Action{Next: "a"}}, order...),
		"成功: → c （既定）", "失敗: ↩ 差し戻し: a")
	eq(t, "on_failure だけ（末尾）", table(&defs.Step{ID: "c", Type: "command", OnFailure: &defs.Action{Finish: "success"}}, order...),
		"成功: 成功終了 （既定）", "失敗: 成功終了")
}

func TestTransitionsWithConditions(t *testing.T) {
	order := []string{"a", "b", "c"}
	n := &defs.Step{ID: "b", Type: "worker", Transitions: []defs.CondTransition{{When: "outputs.ok == true", Action: defs.Action{Next: "c"}}}}
	eq(t, "transitions（default なし）", table(n, order...),
		"outputs.ok == true: → c", "上記以外で成功: → c （既定）", "上記以外で失敗: 失敗終了 （既定）")
	n.OnFailure = &defs.Action{Next: "a"}
	eq(t, "transitions と on_failure", table(n, order...),
		"outputs.ok == true: → c", "上記以外で成功: → c （既定）", "上記以外で失敗: ↩ 差し戻し: a")
	n.Transitions = append(n.Transitions, defs.CondTransition{IsDefault: true, Action: defs.Action{Finish: "failure"}})
	eq(t, "transitions（default あり）は on_success / on_failure に進まない", table(n, order...),
		"outputs.ok == true: → c", "上記以外: 失敗終了")
}

func TestGroupTransitionsShowOmittedDefaults(t *testing.T) {
	order := []string{"g", "next"}
	eq(t, "group 指定なし", table(&defs.Step{ID: "g", Type: "group"}, order...),
		"一部成功: 失敗終了 （既定）", "全て失敗: 失敗終了 （既定）", "全て成功: → next （既定）")
	eq(t, "group on_all_failed だけ", table(&defs.Step{ID: "g", Type: "group", OnAllFailed: &defs.Action{Next: "next"}}, order...),
		"一部成功: 失敗終了 （既定）", "全て失敗: → next", "全て成功: → next （既定）")
	eq(t, "group on_all_succeeded あり", table(&defs.Step{ID: "g", Type: "group", OnAllSucceeded: &defs.Action{Finish: "success"}, OnSomeSucceeded: &defs.Action{Next: "next"}}, order...),
		"一部成功: → next", "全て失敗: 失敗終了 （既定）", "全て成功: 成功終了")
	eq(t, "group on_success（全て成功の既定を上書き）", table(&defs.Step{ID: "next", Type: "group", OnSuccess: &defs.Action{Next: "g"}}, order...),
		"一部成功: 失敗終了 （既定）", "全て失敗: 失敗終了 （既定）", "全て成功: ↩ 差し戻し: g")
}

func childTable(n *defs.Step, order ...string) []string {
	return rowsOf(transitionsHTML(n, order, "", groupChildFallback(n, order, "")))
}

func TestSequentialGroupChildDefaults(t *testing.T) {
	order := []string{"a", "b", "c"}
	eq(t, "子（指定なし・途中）", childTable(&defs.Step{ID: "a", Type: "command"}, order...),
		"成功: → b （既定）", "失敗: → b（失敗しても続行） （既定）")
	eq(t, "子（指定なし・末尾）", childTable(&defs.Step{ID: "c", Type: "command"}, order...),
		"成功: group の集約へ （既定）", "失敗: group の集約へ（失敗しても続行） （既定）")
	eq(t, "子の finish は group の終了", childTable(&defs.Step{ID: "b", Type: "command", OnSuccess: &defs.Action{Finish: "success"}, OnFailure: &defs.Action{Next: "a"}}, order...),
		"成功: group を成功終了", "失敗: ↩ 差し戻し: a")
	eq(t, "子 group（指定なし）", childTable(&defs.Step{ID: "a", Type: "group"}, order...),
		"一部成功: 失敗として下の遷移に従う", "全て失敗: 失敗として下の遷移に従う", "全て成功: → b （既定）", "失敗: → b（失敗しても続行） （既定）")
	eq(t, "子 group（on_all_failed）", childTable(&defs.Step{ID: "a", Type: "group", OnAllFailed: &defs.Action{Next: "c"}}, order...),
		"一部成功: 失敗として下の遷移に従う", "全て失敗: → c", "全て成功: → b （既定）", "失敗: → b（失敗しても続行） （既定）")
	eq(t, "子 group（on_failure）", childTable(&defs.Step{ID: "a", Type: "group", OnFailure: &defs.Action{Next: "c"}}, order...),
		"一部成功: 失敗として下の遷移に従う", "全て失敗: 失敗として下の遷移に従う", "全て成功: → b （既定）", "失敗: → c")
	eq(t, "子 group（集約分岐をすべて指定）", childTable(&defs.Step{ID: "a", Type: "group", OnAllSucceeded: &defs.Action{Next: "b"}, OnSomeSucceeded: &defs.Action{Next: "c"}, OnAllFailed: &defs.Action{Finish: "failure"}}, order...),
		"一部成功: → c", "全て失敗: group を失敗終了", "全て成功: → b")
}

func TestSkippableStepsShowSkipPath(t *testing.T) {
	order := []string{"g", "next"}
	eq(t, "when 付き group（on_all_succeeded あり）", table(&defs.Step{ID: "g", Type: "group", When: "x", OnAllSucceeded: &defs.Action{Finish: "success"}}, order...),
		"一部成功: 失敗終了 （既定）", "全て失敗: 失敗終了 （既定）", "全て成功: 成功終了", "スキップ時: → next （既定）")
	eq(t, "when 付き group（集約分岐なし）", table(&defs.Step{ID: "g", Type: "group", When: "x", OnSuccess: &defs.Action{Finish: "success"}}, order...),
		"一部成功: 失敗終了 （既定）", "全て失敗: 失敗終了 （既定）", "全て成功・スキップ時: 成功終了")
	eq(t, "when 付きステップ", table(&defs.Step{ID: "g", Type: "command", When: "x"}, order...),
		"成功・スキップ時: → next （既定）", "失敗: 失敗終了 （既定）")
}

func TestGroupChildrenTablesByExecution(t *testing.T) {
	r := &renderer{maxDepth: 1}
	view := sessionView{bind: func(s string) string { return s }}
	group := func(exec string) *defs.Step {
		return &defs.Step{ID: "g", Type: "group", Execution: exec, Steps: []*defs.Step{{ID: "x", Type: "command"}, {ID: "y", Type: "command"}}}
	}
	seq := r.node(group("sequential"), []string{"g"}, view, 0, nil, "", "")
	if !strings.Contains(seq, "失敗しても続行") || !strings.Contains(seq, "group の集約へ") {
		t.Fatalf("順次の group の子には既定の遷移を表示する:\n%s", seq)
	}
	par := r.node(group("parallel"), []string{"g"}, view, 0, nil, "", "")
	if strings.Contains(par, "失敗しても続行") || strings.Count(par, `<table class="tr">`) != 1 {
		t.Fatalf("並列の group の子には遷移の表を出さない（group 自身の表だけ）:\n%s", par)
	}
}
