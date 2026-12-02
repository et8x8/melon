package validate_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/et8x8/melon/internal/config"
	"github.com/et8x8/melon/internal/engine/enginetest"
	"github.com/et8x8/melon/internal/validate"
	"github.com/et8x8/melon/templates"
)

// initDir は yesand init と同じ雛形を展開したディレクトリを作る。
func initDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	err := fs.WalkDir(templates.Init, templates.InitRoot, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := templates.Init.ReadFile(p)
		if err != nil {
			return err
		}
		enginetest.Write(t, dir, strings.TrimPrefix(p, templates.InitRoot+"/"), string(b))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func run(t *testing.T, dir string) []validate.Issue {
	t.Helper()
	r, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	cfg, err := config.Load(r)
	if err != nil {
		t.Fatal(err)
	}
	return validate.All(r, cfg)
}

func expectError(t *testing.T, issues []validate.Issue, substr string) {
	t.Helper()
	for _, i := range validate.Errors(issues) {
		if strings.Contains(i.Message, substr) {
			return
		}
	}
	t.Fatalf("エラー %q が見つかりません:\n%s", substr, validate.Format(issues))
}

func TestTemplatesAreValid(t *testing.T) {
	issues := run(t, initDir(t))
	if len(issues) > 0 {
		t.Fatalf("雛形は警告なしで検証を通るべき:\n%s", validate.Format(issues))
	}
}

const minimalWorkflow = `---
id: parent
kind: workflow
description: テスト
---
steps:
  - id: call
    type: step
    uses: %s
`

func TestRejectsCallingWorkflows(t *testing.T) {
	dir := initDir(t)
	enginetest.Write(t, dir, "workflows/parent.yaml", strings.Replace(minimalWorkflow, "%s", "workflows/other", 1))
	expectError(t, run(t, dir), "workflows/ は他から呼び出せません")
}

func TestRejectsStepCycles(t *testing.T) {
	dir := initDir(t)
	step := func(id, uses string) string {
		return "---\nid: " + id + "\nkind: step\ndescription: x\n---\nsteps:\n  - id: c\n    type: step\n    uses: " + uses + "\n"
	}
	enginetest.Write(t, dir, "steps/step-a.yaml", step("step-a", "steps/step-b"))
	enginetest.Write(t, dir, "steps/step-b.yaml", step("step-b", "steps/step-a"))
	expectError(t, run(t, dir), "循環")
}

func TestRejectsMissingSession(t *testing.T) {
	dir := initDir(t)
	p := filepath.Join(dir, "workflows/feature-pr.yaml")
	b, _ := os.ReadFile(p)
	s := strings.Replace(string(b), "  implementer:\n    worker: go-programmer\n    max_retries: 3             # implement-go の中での差し戻し上限（fix での再利用も数える）\n", "", 1)
	if s == string(b) {
		t.Fatal("雛形の置き換えに失敗")
	}
	enginetest.Write(t, dir, "workflows/feature-pr.yaml", s)
	expectError(t, run(t, dir), `"implementer"`)
}

func TestRejectsWorkerOrModelOnWorkerStep(t *testing.T) {
	for _, key := range []string{"worker: go-programmer", "model: x"} {
		dir := initDir(t)
		enginetest.Write(t, dir, "workflows/w.yaml", `---
id: w
kind: workflow
description: x
---
sessions:
  impl:
    worker: go-programmer
steps:
  - id: a
    type: worker
    session: impl
    prompt: hi
    `+key+`
`)
		expectError(t, run(t, dir), "workflows/ の sessions: に記述")
	}
}

const parallelWorkflow = `---
id: par
kind: workflow
description: x
---
sessions:
  a:
    worker: %s
  b:
    worker: %s
steps:
  - id: g
    type: group
    execution: parallel
    steps:
      - id: x
        type: worker
        session: a
        prompt: hi
      - id: y
        type: worker
        session: b
        prompt: hi
`

func TestRejectsParallelWriters(t *testing.T) {
	dir := initDir(t)
	wf := strings.Replace(strings.Replace(parallelWorkflow, "%s", "go-programmer", 1), "%s", "go-programmer", 1)
	enginetest.Write(t, dir, "workflows/par.yaml", wf)
	expectError(t, run(t, dir), "並列書き込みは禁止")
}

func TestAllowsParallelReadOnly(t *testing.T) {
	dir := initDir(t)
	wf := strings.Replace(strings.Replace(parallelWorkflow, "%s", "code-inspector", 1), "%s", "reviewer", 1)
	wf += `  - id: cmds
    type: group
    execution: parallel
    steps:
      - id: c1
        type: command
        cmd: "true"
      - id: c2
        type: command
        cmd: "true"
`
	enginetest.Write(t, dir, "workflows/par.yaml", wf)
	if errs := validate.Errors(run(t, dir)); len(errs) > 0 {
		t.Fatalf("読み取り専用の並列は許可されるべき:\n%s", validate.Format(errs))
	}
}

func TestSchemaVersion(t *testing.T) {
	for _, c := range []struct{ body, want string }{
		{"defaults: {}\n", "schema_version がありません"},
		{"schema_version: 2\n", "対応していません"},
		{"schema_version: 1\n", "必須の項目がありません"},
	} {
		if _, err := config.Parse([]byte(c.body)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%q: %v（%q を含むべき）", c.body, err, c.want)
		}
	}
}

func TestSchemaVersionMustBeYAMLInteger(t *testing.T) {
	if _, err := config.Parse([]byte("schema_version: 1.0\n")); err == nil || !strings.Contains(err.Error(), "整数") {
		t.Fatalf("%v", err)
	}
}

func TestRejectsNonoEnvInSandboxedCommand(t *testing.T) {
	dir := initDir(t)
	enginetest.Write(t, dir, "workflows/nono-env.yaml", "---\nid: nono-env\nkind: workflow\ndescription: x\n---\nsteps:\n"+
		"  - { id: t, type: command, sandbox: true, cmd: \"true\", env: { NONO_ALLOW: / } }\n")
	expectError(t, run(t, dir), "NONO_ で始まる変数は使えません")
}

func TestRejectsParallelWorkersWhenNonoDisabled(t *testing.T) {
	dir := initDir(t)
	p := filepath.Join(dir, "config.yaml")
	b, _ := os.ReadFile(p)
	s := strings.Replace(string(b), "  enabled: true\n", "  enabled: false\n", 1)
	if s == string(b) {
		t.Fatal("雛形の置き換えに失敗")
	}
	enginetest.Write(t, dir, "config.yaml", s)
	wf := strings.Replace(strings.Replace(parallelWorkflow, "%s", "code-inspector", 1), "%s", "reviewer", 1)
	enginetest.Write(t, dir, "workflows/par.yaml", wf)
	// nono でラップしないと読み取り専用の設定が効かないため、並列のワーカーは書き込めるものとして拒否する
	expectError(t, run(t, dir), "並列書き込みは禁止")
}

// nestedWorkflow は、順次の group の中に、入れ子の子 group と同じ階層のステップ recover がある（specs/02 のシナリオ）。
const nestedWorkflow = `---
id: nested
kind: workflow
description: x
---
steps:
  - id: before
    type: command
    cmd: "true"
  - id: outer
    type: group
    steps:
      - id: inner
        type: group
        on_all_failed: { next: recover }
        steps:
          - { id: c1, type: command, cmd: "true", on_failure: { next: c2 } }
          - { id: c2, type: command, cmd: "true", on_success: { finish: success } }
      - id: recover
        type: command
        cmd: "true"
        transitions:
          - when: "exit_code == 0"
            finish: success
          - default: { next: inner }
`

func TestNestedGroupAllowsSameLevelTransitions(t *testing.T) {
	dir := initDir(t)
	enginetest.Write(t, dir, "workflows/nested.yaml", nestedWorkflow)
	if errs := validate.Errors(run(t, dir)); len(errs) > 0 {
		t.Fatalf("順次の group の中では、同じ階層への遷移と finish を書けるべき:\n%s", validate.Format(errs))
	}
}

func TestNestedGroupRejectsOtherLevelTransitions(t *testing.T) {
	for name, c := range map[string][2]string{
		"子から親の階層へ":        {"on_all_failed: { next: recover }", "on_all_failed: { next: before }"},
		"子から別の group の中へ": {"cmd: \"true\"\n        transitions:", "cmd: \"true\"\n        on_failure: { next: c1 }\n        transitions:"},
		"孫から親の階層へ":        {"on_success: { finish: success } }", "on_success: { next: recover } }"},
		"最上位から group の中へ": {"  - id: before\n    type: command\n    cmd: \"true\"\n", "  - id: before\n    type: command\n    cmd: \"true\"\n    on_success: { next: c1 }\n"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := initDir(t)
			if !strings.Contains(nestedWorkflow, c[0]) {
				t.Fatalf("置き換え元がありません: %s", c[0])
			}
			enginetest.Write(t, dir, "workflows/nested.yaml", strings.Replace(nestedWorkflow, c[0], c[1], 1))
			expectError(t, run(t, dir), "同じ階層のステップにありません")
		})
	}
}

func TestParallelGroupChildrenCannotTransition(t *testing.T) {
	for _, k := range []string{"on_success: { next: c2 }", "on_failure: { finish: failure }", "transitions: [{ default: { finish: success } }]"} {
		dir := initDir(t)
		wf := strings.Replace(nestedWorkflow, "        on_all_failed: { next: recover }\n", "        execution: parallel\n", 1)
		wf = strings.Replace(wf, `{ id: c1, type: command, cmd: "true", on_failure: { next: c2 } }`, `{ id: c1, type: command, cmd: "true", `+k+` }`, 1)
		wf = strings.Replace(wf, `{ id: c2, type: command, cmd: "true", on_success: { finish: success } }`, `{ id: c2, type: command, cmd: "true" }`, 1)
		enginetest.Write(t, dir, "workflows/nested.yaml", wf)
		expectError(t, run(t, dir), "並列（execution: parallel）の group の子には遷移")
	}
	// 並列の group の子 group も、集約分岐を持てない
	dir := initDir(t)
	wf := strings.Replace(nestedWorkflow, "    type: group\n    steps:\n      - id: inner", "    type: group\n    execution: parallel\n    steps:\n      - id: inner", 1)
	wf = strings.Replace(wf, "        transitions:\n          - when: \"exit_code == 0\"\n            finish: success\n          - default: { next: inner }\n", "", 1)
	enginetest.Write(t, dir, "workflows/nested.yaml", wf)
	expectError(t, run(t, dir), "（on_all_failed）")
}
