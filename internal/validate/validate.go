// Package validate は、定義ファイルの起動前バリデーション（呼び出しルール・循環参照・セッション契約・並列制約など）を行う。
package validate

import (
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"

	"github.com/et8x8/melon/internal/config"
	"github.com/et8x8/melon/internal/defs"
	"github.com/et8x8/melon/internal/expr"
	"github.com/et8x8/melon/internal/value"
)

// Issue は検証で見つかった問題。
type Issue struct {
	Level   string `json:"level"` // error | warning
	File    string `json:"file"`
	Message string `json:"message"`
}

// Collector は問題を集める。
type Collector struct{ Issues []Issue }

func (c *Collector) errorf(file, format string, a ...any) {
	c.Issues = append(c.Issues, Issue{Level: "error", File: file, Message: fmt.Sprintf(format, a...)})
}

func (c *Collector) warnf(file, format string, a ...any) {
	c.Issues = append(c.Issues, Issue{Level: "warning", File: file, Message: fmt.Sprintf(format, a...)})
}

// Errors はエラーだけを返す。
func Errors(issues []Issue) []Issue {
	var out []Issue
	for _, i := range issues {
		if i.Level == "error" {
			out = append(out, i)
		}
	}
	return out
}

// Warnings は警告だけを返す。
func Warnings(issues []Issue) []Issue {
	var out []Issue
	for _, i := range issues {
		if i.Level != "error" {
			out = append(out, i)
		}
	}
	return out
}

// Format は問題を 1 行ずつの文字列にする。
func Format(issues []Issue) string {
	lines := make([]string, len(issues))
	for i, is := range issues {
		l := "警告"
		if is.Level == "error" {
			l = "エラー"
		}
		lines[i] = fmt.Sprintf("%s: %s: %s", l, is.File, is.Message)
	}
	return strings.Join(lines, "\n")
}

var stepTypes = []string{"worker", "command", "step", "group", "session", "human_approval"}

// sessionNameRE はセッション名（ディレクトリ名にも使うため、使える文字を限る）。
var sessionNameRE = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]{0,63}$`)
var stepIDRE = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]*$`)
var inputRefRE = regexp.MustCompile(`inputs\.([A-Za-z_][A-Za-z0-9_-]*)`)
var quotedTemplateRE = regexp.MustCompile(`['"]\$\{[^}]*\}['"]`)

// removedStepKeys は type: worker などに直接書けない項目（workflows/ の sessions に書く）。
var removedStepKeys = []struct{ key, hint string }{
	{"worker", "ワーカーは workflows/ の sessions.<名前>.worker で指定し、ステップには session を書いてください（セッション定義は workflows/ の sessions: に記述します）"},
	{"model", "model は workflows/ の sessions.<名前>.model か workflow の model で指定してください（セッション定義は workflows/ の sessions: に記述します）"},
	{"effort", "effort は workflows/ の sessions.<名前>.effort か workflow の effort で指定してください（セッション定義は workflows/ の sessions: に記述します）"},
	{"reuse_session_of", "同じセッションを使うステップには同じ session を書いてください"},
}

var outputTypes = []string{"boolean", "number", "integer", "string", "array", "object"}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

type ctx struct {
	root     *os.Root
	cfg      *config.Config
	workers  map[string]*defs.Definition
	steps    map[string]*defs.Definition
	agents   map[string]*defs.Definition
	flows    map[string]*defs.Definition
	stepIDs  map[string]bool
	workerID map[string]bool
}

func checkHeader(c *Collector, d *defs.Definition, kind defs.Kind) {
	h := d.Header
	id, ok := h["id"].(string)
	if !ok || id == "" {
		c.errorf(d.RelPath, "ヘッダに id がありません")
	} else if id != d.Stem() {
		c.errorf(d.RelPath, "ヘッダの id %q がファイル名 %q と一致しません", id, d.Stem())
	}
	if k, _ := h["kind"].(string); k != string(kind) {
		c.errorf(d.RelPath, "ヘッダの kind は %q にしてください（現在: %s）", kind, value.Stringify(h["kind"]))
	}
	if s, _ := h["description"].(string); s == "" {
		c.errorf(d.RelPath, "ヘッダに description がありません")
	}
	for _, k := range []string{"tags", "inputs", "outputs"} {
		if v, ok := h[k]; ok && !value.IsStringArray(v) {
			c.errorf(d.RelPath, "ヘッダの %s は文字列の配列にしてください", k)
		}
	}
}

func checkTemplate(c *Collector, file, where string, v any) {
	s, ok := v.(string)
	if !ok {
		return
	}
	for _, e := range expr.TemplateExpressions(s) {
		if err := expr.Check(e); err != nil {
			c.errorf(file, "%s: %v", where, err)
		}
	}
}

func checkAction(c *Collector, file, where string, a any, present bool, siblings map[string]bool) {
	if !present {
		return
	}
	m, ok := a.(map[string]any)
	if !ok {
		c.errorf(file, "%s はマッピングで指定してください", where)
		return
	}
	next, hasNext := m["next"]
	finish, hasFinish := m["finish"]
	if hasNext && next == nil {
		hasNext = false
	}
	if hasFinish && finish == nil {
		hasFinish = false
	}
	if hasNext == hasFinish {
		c.errorf(file, "%s には next と finish のどちらか一方だけを指定してください", where)
		return
	}
	if hasFinish && finish != "success" && finish != "failure" {
		c.errorf(file, "%s.finish は success か failure です", where)
	}
	if hasNext {
		if s, ok := next.(string); !ok || !siblings[s] {
			c.errorf(file, "%s.next の遷移先 %q が同じ階層のステップにありません", where, value.Stringify(next))
		}
	}
}

// writesWorktree は worktree に書き込めるワーカー（sandbox.write_allow に ${WORKTREE} を含む、または nono.enabled が false）か。
func (x *ctx) writesWorktree(workerID string) bool {
	d := x.workers[workerID]
	if d == nil {
		return false
	}
	// nono でラップしないときはプロファイルの権限が効かないため、どのワーカーも worktree へ書き込めるものとして扱う
	if !x.cfg.NonoEnabled() {
		return true
	}
	sb, _ := d.Body["sandbox"].(map[string]any)
	for _, p := range value.Strings(sb["write_allow"]) {
		if strings.Contains(p, "${WORKTREE}") {
			return true
		}
	}
	// 継承するプロファイルの許可は確かめられないので、書き込めるものとして扱う
	if len(value.Strings(sb["nono_extends"])) > 0 {
		return true
	}
	// エージェント候補の CLI アダプタの書き込み許可も、実際の起動ではワーカーの権限に加わる
	var clis []string
	switch a := d.Body["agent"].(type) {
	case map[string]any:
		if c, ok := a["cli"].(string); ok {
			clis = append(clis, c)
		}
	case string:
		if id, err := defs.AgentIDFromRef(a); err == nil && x.agents[id] != nil {
			for _, c := range value.AsArray(x.agents[id].Body["candidates"]) {
				if m, ok := c.(map[string]any); ok {
					if s, ok := m["cli"].(string); ok {
						clis = append(clis, s)
					}
				}
			}
		}
	}
	for _, c := range clis {
		if ad := x.cfg.CLIs[c]; ad != nil {
			if len(ad.NonoExtends) > 0 {
				return true
			}
			for _, p := range ad.WritePaths {
				if strings.Contains(p, "${WORKTREE}") {
					return true
				}
			}
		}
	}
	return false
}

type resolver func(local string) string

func childResolver(node map[string]any, parent resolver) resolver {
	m, _ := node["sessions"].(map[string]any)
	return func(local string) string {
		if s, ok := m[local].(string); ok {
			return parent(s)
		}
		return parent(local)
	}
}

func stepsOf(body map[string]any) []map[string]any {
	arr, _ := body["steps"].([]any)
	out := make([]map[string]any, 0, len(arr))
	for _, e := range arr {
		if m, ok := e.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

// sessionsUsed はステップ（再利用ステップの中も含む）が使うワークフローのセッション名の集合。
func (x *ctx) sessionsUsed(node map[string]any, resolve resolver, trail map[string]bool) map[string]bool {
	out := map[string]bool{}
	t, _ := node["type"].(string)
	switch t {
	case "worker", "session":
		if s, ok := node["session"].(string); ok {
			if g := resolve(s); g != "" {
				out[g] = true
			}
		}
	case "group":
		for _, ch := range stepsOf(node) {
			for g := range x.sessionsUsed(ch, resolve, trail) {
				out[g] = true
			}
		}
	case "step":
		uses, _ := node["uses"].(string)
		id, err := defs.StepIDFromUses(uses)
		if err != nil {
			return out
		}
		d := x.steps[id]
		if d == nil || trail[id] {
			return out
		}
		r := childResolver(node, resolve)
		nt := copySet(trail)
		nt[id] = true
		for _, ch := range stepsOf(d.Body) {
			for g := range x.sessionsUsed(ch, r, nt) {
				out[g] = true
			}
		}
	}
	return out
}

func copySet(m map[string]bool) map[string]bool {
	out := make(map[string]bool, len(m)+1)
	for k, v := range m {
		out[k] = v
	}
	return out
}

// checkParallel はワークフローから呼び出し先の steps/ までたどり、並列実行の group を検査する。
//   - 同じセッションを並列の子が同時に使わない
//   - worktree に書き込むワーカー（のセッション）を含む子があるなら、他の子にワーカーを含めない
func (x *ctx) checkParallel(c *Collector, file string, steps []map[string]any, resolve resolver, workerOf func(string) string, trail map[string]bool) {
	for _, s := range steps {
		t, _ := s["type"].(string)
		id, _ := s["id"].(string)
		if t == "group" {
			children := stepsOf(s)
			if s["execution"] == "parallel" {
				used := make([]map[string]bool, len(children))
				for i, ch := range children {
					used[i] = x.sessionsUsed(ch, resolve, trail)
				}
				seen := map[string]int{}
				for i, set := range used {
					for _, g := range sortedSet(set) {
						if j, ok := seen[g]; ok && j != i {
							c.errorf(file, "ステップ %q: 並列実行の子ステップが同じセッション %q を使っています。sequential にしてください", id, g)
						}
						seen[g] = i
					}
				}
				writers, withWorkers := 0, 0
				for _, set := range used {
					if len(set) > 0 {
						withWorkers++
					}
					for g := range set {
						if x.writesWorktree(workerOf(g)) {
							writers++
							break
						}
					}
				}
				if writers > 0 && withWorkers > 1 {
					c.errorf(file, "ステップ %q: 並列実行の子ステップに worktree へ書き込むワーカーがあり、他の子にもワーカーがあります。"+
						"同一 worktree への並列書き込みは禁止されているため、sequential にするか、書き込むワーカーを別の実行（別の worktree）に分けてください", id)
				}
			}
			x.checkParallel(c, file, children, resolve, workerOf, trail)
		} else if t == "step" {
			uses, _ := s["uses"].(string)
			sid, err := defs.StepIDFromUses(uses)
			if err != nil {
				continue
			}
			d := x.steps[sid]
			if d == nil || trail[sid] {
				continue
			}
			nt := copySet(trail)
			nt[sid] = true
			x.checkParallel(c, d.RelPath, stepsOf(d.Body), childResolver(s, resolve), workerOf, nt)
		}
	}
}

func sortedSet(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// sessionNamesOf はファイルで使えるセッション名（workflow: sessions のキー、step: sessions の配列）。
func sessionNamesOf(body map[string]any) map[string]bool {
	out := map[string]bool{}
	switch v := body["sessions"].(type) {
	case []any:
		for _, s := range value.Strings(v) {
			out[s] = true
		}
	case map[string]any:
		for k := range v {
			out[k] = true
		}
	}
	return out
}

func collectIDs(c *Collector, file string, steps any, into map[string]bool) {
	arr, ok := steps.([]any)
	if !ok {
		return
	}
	for _, e := range arr {
		s, ok := e.(map[string]any)
		if !ok {
			c.errorf(file, "steps の要素はマッピングで指定してください")
			continue
		}
		id, ok := s["id"].(string)
		if !ok || id == "" {
			c.errorf(file, "id のないステップがあります")
			continue
		}
		if !stepIDRE.MatchString(id) {
			c.errorf(file, "ステップ id %q は英字で始まる英数字・_・- にしてください", id)
		}
		if into[id] {
			c.errorf(file, "ステップ id %q が重複しています（入れ子も含めてファイル内で一意）", id)
		}
		into[id] = true
		if s["type"] == "group" {
			collectIDs(c, file, s["steps"], into)
		}
	}
}

var transitionKeys = []string{"on_success", "on_failure", "transitions", "on_all_succeeded", "on_some_succeeded", "on_all_failed"}

// checkSteps は同じ階層のステップを検査する。parentExec は親の group の実行方式（最上位なら空、sequential / parallel）。
// 遷移先は同じ階層のステップ・group だけ。並列の group の子は個別の遷移を持てない（結果は親の group の集約に返す）。
func (x *ctx) checkSteps(c *Collector, file string, steps []map[string]any, parentExec string, sessionNames map[string]bool) {
	siblings := map[string]bool{}
	for _, s := range steps {
		if id, ok := s["id"].(string); ok {
			siblings[id] = true
		}
	}
	for _, s := range steps {
		id, ok := s["id"].(string)
		if !ok {
			continue
		}
		where := fmt.Sprintf("ステップ %q", id)
		t, _ := s["type"].(string)
		if !contains(stepTypes, t) {
			c.errorf(file, "%s: type は %s のいずれかです", where, strings.Join(stepTypes, " / "))
			continue
		}
		if w, ok := s["when"]; ok {
			switch wv := w.(type) {
			case string:
				checkTemplate(c, file, where+".when", wv)
				if !strings.Contains(wv, "${") {
					if err := expr.Check(wv); err != nil {
						c.errorf(file, "%s.when: %v", where, err)
					}
				}
			case bool:
			default:
				c.errorf(file, "%s.when は式（文字列）か真偽値です", where)
			}
		}

		// 遷移
		if parentExec == "parallel" {
			for _, k := range transitionKeys {
				if _, ok := s[k]; ok {
					c.errorf(file, "%s: 並列（execution: parallel）の group の子には遷移（%s）を書けません。結果は親の group の集約で分岐してください", where, k)
				}
			}
		} else {
			for _, k := range []string{"on_success", "on_failure"} {
				v, ok := s[k]
				checkAction(c, file, where+"."+k, v, ok, siblings)
			}
			if tv, ok := s["transitions"]; ok {
				arr, isArr := tv.([]any)
				if !isArr {
					c.errorf(file, "%s.transitions は配列で指定してください", where)
				}
				for i, e := range arr {
					w := fmt.Sprintf("%s.transitions[%d]", where, i)
					tm, ok := e.(map[string]any)
					if !ok {
						c.errorf(file, "%s はマッピングで指定してください", w)
						continue
					}
					dv, isDefault := tm["default"]
					when, hasWhen := tm["when"].(string)
					if !isDefault && !hasWhen {
						c.errorf(file, "%s には when か default が必要です", w)
					}
					if isDefault && hasWhen {
						c.errorf(file, "%s の when と default は同時に書けません", w)
					}
					if hasWhen {
						if err := expr.Check(when); err != nil {
							c.errorf(file, "%s.when: %v", w, err)
						}
					}
					// `- default: { finish: failure }` 形式も受け付ける
					action := map[string]any{}
					if dm, ok := dv.(map[string]any); isDefault && ok {
						action = dm
					} else {
						for _, k := range []string{"next", "finish"} {
							if v, ok := tm[k]; ok {
								action[k] = v
							}
						}
					}
					checkAction(c, file, w, action, true, siblings)
				}
			}
		}

		// type: worker などに直接書けない項目
		for _, r := range removedStepKeys {
			if _, ok := s[r.key]; ok {
				c.errorf(file, "%s: %s は使えません。%s", where, r.key, r.hint)
			}
		}
		if mr, ok := s["max_retries"]; ok {
			switch {
			case t == "worker":
				c.errorf(file, "%s: worker ステップの差し戻し上限は workflows/ の sessions.<名前>.max_retries で指定してください", where)
			case t != "step":
				c.errorf(file, "%s: max_retries は type: step にだけ指定できます", where)
			case !value.IsInteger(mr) || mr.(float64) < 0:
				c.errorf(file, "%s.max_retries は 0 以上の整数です", where)
			}
		}
		if v, ok := s["count_as_retry"]; ok {
			if t != "worker" {
				c.errorf(file, "%s: count_as_retry は type: worker にだけ指定できます", where)
			} else if _, isBool := v.(bool); !isBool {
				c.errorf(file, "%s.count_as_retry は真偽値です", where)
			}
		}
		for _, k := range []string{"timeout_minutes", "timeout_seconds"} {
			if v, ok := s[k]; ok {
				if f, isNum := v.(float64); !isNum || f <= 0 {
					c.errorf(file, "%s.%s は正の数値です", where, k)
				}
			}
		}
		if t == "worker" || t == "session" {
			sess, ok := s["session"].(string)
			if !ok {
				c.errorf(file, "%s: session を指定してください", where)
			} else if !sessionNames[sess] {
				c.errorf(file, "%s: セッション %q がこのファイルの sessions にありません（workflows/ は定義、steps/ は要求の一覧に書いてください）", where, sess)
			}
		} else if _, ok := s["session"]; ok {
			c.errorf(file, "%s: session は type: worker / session にだけ指定できます", where)
		}

		switch t {
		case "session":
			if a := s["action"]; a != "clear" && a != "compact" {
				c.errorf(file, "%s: action は clear か compact です", where)
			}
		case "worker":
			if _, ok := s["prompt"].(string); !ok {
				c.errorf(file, "%s: prompt を指定してください", where)
			}
			checkTemplate(c, file, where+".prompt", s["prompt"])
		case "command":
			cmd, ok := s["cmd"].(string)
			if !ok || strings.TrimSpace(cmd) == "" {
				c.errorf(file, "%s: cmd を指定してください", where)
			}
			checkTemplate(c, file, where+".cmd", cmd)
			if quotedTemplateRE.MatchString(cmd) {
				c.warnf(file, "%s.cmd: ${...} は自動でシェルクォートされます。引用符で囲む必要はありません", where)
			}
			if env, ok := s["env"]; ok {
				em, isMap := env.(map[string]any)
				if !isMap {
					c.errorf(file, "%s.env はマッピングです", where)
				}
				for k, v := range em {
					switch v.(type) {
					case string, float64, bool:
						checkTemplate(c, file, where+".env."+k, v)
					default:
						c.errorf(file, "%s.env.%s は文字列です", where, k)
					}
					if sb, has := s["sandbox"]; has && sb != false && strings.HasPrefix(k, "NONO_") {
						c.errorf(file, "%s.env.%s: サンドボックス付き command の env に NONO_ で始まる変数は使えません（nono の設定として読まれます）", where, k)
					}
				}
			}
			if cwd, ok := s["cwd"]; ok {
				if _, isStr := cwd.(string); !isStr {
					c.errorf(file, "%s.cwd は文字列です", where)
				}
				checkTemplate(c, file, where+".cwd", cwd)
			}
			if sb, ok := s["sandbox"]; ok {
				switch sv := sb.(type) {
				case bool:
				case map[string]any:
					for k, v := range sv {
						if !contains([]string{"read_allow", "write_allow", "network_allow_domains", "nono_extends"}, k) {
							c.errorf(file, "%s.sandbox.%s は未知の項目です", where, k)
						} else if !value.IsStringArray(v) {
							c.errorf(file, "%s.sandbox.%s は文字列の配列です", where, k)
						}
					}
				default:
					c.errorf(file, "%s.sandbox は true / false かマッピングです", where)
				}
			}
		case "step":
			uses, ok := s["uses"].(string)
			if !ok {
				c.errorf(file, "%s: uses を指定してください（steps/<id>）", where)
				break
			}
			if strings.HasPrefix(strings.TrimPrefix(uses, "./"), "workflows/") {
				c.errorf(file, "%s: workflows/ は他から呼び出せません（再呼び出しは禁止されています）。再利用部品は steps/ に置いてください", where)
				break
			}
			sid, err := defs.StepIDFromUses(uses)
			if err != nil {
				c.errorf(file, "%s: %v", where, err)
				break
			}
			if !x.stepIDs[sid] {
				c.errorf(file, "%s: 再利用ステップ %q が steps/ にありません", where, sid)
			}
			if w, ok := s["with"]; ok {
				if wm, isMap := w.(map[string]any); !isMap {
					c.errorf(file, "%s.with はマッピングです", where)
				} else {
					for k, v := range wm {
						checkTemplate(c, file, where+".with."+k, v)
					}
				}
			}
			callee := x.steps[sid]
			if callee == nil {
				break
			}
			required := sessionNamesOf(callee.Body)
			mapping := map[string]string{}
			if mv, ok := s["sessions"]; ok {
				mm, isMap := mv.(map[string]any)
				valid := isMap
				for _, v := range mm {
					if _, isStr := v.(string); !isStr {
						valid = false
					}
				}
				if !valid {
					c.errorf(file, "%s.sessions は「要求セッション名: このファイルのセッション名」のマッピングです", where)
					break
				}
				for k, v := range mm {
					mapping[k] = v.(string)
				}
			}
			for _, k := range sortedKeys(mapping) {
				v := mapping[k]
				if !required[k] {
					c.errorf(file, "%s.sessions: 呼び出し先 %s はセッション %q を要求していません", where, callee.RelPath, k)
				}
				if !sessionNames[v] {
					c.errorf(file, "%s.sessions.%s: セッション %q がこのファイルの sessions にありません", where, k, v)
				}
			}
			for _, r := range sortedSet(required) {
				if _, mapped := mapping[r]; !mapped && !sessionNames[r] {
					c.errorf(file, "%s: 呼び出し先 %s が要求するセッション %q を、このファイルの sessions で提供していません（未提供のセッション名: %s。同名で定義するか、sessions で割り当ててください）", where, callee.RelPath, r, r)
				}
			}
		case "group":
			children := stepsOf(s)
			if arr, ok := s["steps"].([]any); !ok || len(arr) == 0 {
				c.errorf(file, "%s: group には子 steps が必要です", where)
			} else {
				exec, _ := s["execution"].(string)
				if exec == "" {
					exec = "sequential"
				}
				x.checkSteps(c, file, children, exec, sessionNames)
			}
			if e, ok := s["execution"]; ok && e != "sequential" && e != "parallel" {
				c.errorf(file, "%s.execution は sequential か parallel です", where)
			}
			if parentExec != "parallel" {
				for _, k := range []string{"on_all_succeeded", "on_some_succeeded", "on_all_failed"} {
					v, ok := s[k]
					checkAction(c, file, where+"."+k, v, ok, siblings)
				}
			}
		case "human_approval":
			if _, ok := s["message"].(string); !ok {
				c.errorf(file, "%s: message を指定してください", where)
			}
			checkTemplate(c, file, where+".message", s["message"])
		}
	}
}

func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func (x *ctx) checkSessionDeclarations(c *Collector, file string, b map[string]any, kind defs.Kind) {
	if kind == defs.KindStep {
		for _, k := range []string{"model", "effort"} {
			if _, ok := b[k]; ok {
				c.errorf(file, "%s は steps/ には書けません（workflows/ の sessions か workflow の %s で指定してください）", k, k)
			}
		}
	}
	v, ok := b["sessions"]
	if !ok {
		return
	}
	if kind == defs.KindStep {
		arr, isArr := v.([]any)
		if !isArr {
			c.errorf(file, "steps/ の sessions は、呼び出し元に要求するセッション名の配列です")
			return
		}
		seen := map[string]bool{}
		for _, n := range arr {
			s, isStr := n.(string)
			switch {
			case !isStr || !sessionNameRE.MatchString(s):
				c.errorf(file, "sessions のセッション名 %q は英字で始まる英数字・_・-（64 文字まで）にしてください", value.Stringify(n))
			case seen[s]:
				c.errorf(file, "sessions のセッション名 %q が重複しています", s)
			default:
				seen[s] = true
			}
		}
		return
	}
	m, isMap := v.(map[string]any)
	if !isMap {
		c.errorf(file, "workflows/ の sessions は「セッション名: {worker, model, effort, max_retries}」のマッピングです")
		return
	}
	for _, name := range value.SortedKeys(m) {
		spec := m[name]
		where := "sessions." + name
		if !sessionNameRE.MatchString(name) {
			c.errorf(file, "セッション名 %q は英字で始まる英数字・_・-（64 文字まで）にしてください", name)
		}
		sm, ok := spec.(map[string]any)
		if !ok {
			c.errorf(file, "%s はマッピングです", where)
			continue
		}
		for _, k := range value.SortedKeys(sm) {
			if !contains([]string{"worker", "model", "effort", "max_retries"}, k) {
				c.errorf(file, "%s.%s は未知の項目です", where, k)
			}
		}
		if w, ok := sm["worker"].(string); !ok {
			c.errorf(file, "%s.worker を指定してください", where)
		} else if !x.workerID[w] {
			c.errorf(file, "%s: ワーカー %q が workers/ にありません", where, w)
		}
		for _, k := range []string{"model", "effort"} {
			if v, ok := sm[k]; ok {
				if _, isStr := v.(string); !isStr {
					c.errorf(file, "%s.%s は文字列です", where, k)
				}
			}
		}
		if mr, ok := sm["max_retries"]; ok && (!value.IsInteger(mr) || mr.(float64) < 0) {
			c.errorf(file, "%s.max_retries は 0 以上の整数です", where)
		}
	}
}

func (x *ctx) validateFlow(c *Collector, d *defs.Definition, kind defs.Kind) {
	checkHeader(c, d, kind)
	b := d.Body
	file := d.RelPath
	arr, ok := b["steps"].([]any)
	if !ok || len(arr) == 0 {
		c.errorf(file, "steps がありません")
		return
	}
	for _, k := range []string{"model", "effort"} {
		if v, ok := b[k]; ok && kind == defs.KindWorkflow {
			if _, isStr := v.(string); !isStr {
				c.errorf(file, "%s は文字列です", k)
			}
		}
	}
	if ms, ok := b["max_steps"]; ok && (!value.IsInteger(ms) || ms.(float64) <= 0) {
		c.errorf(file, "max_steps は 1 以上の整数です")
	}
	declaredInputs := map[string]bool{}
	if iv, ok := b["inputs"]; ok {
		im, isMap := iv.(map[string]any)
		if !isMap {
			c.errorf(file, "inputs はマッピングです")
		}
		for _, name := range value.SortedKeys(im) {
			declaredInputs[name] = true
			spec := im[name]
			if spec == nil {
				continue
			}
			sm, isMap := spec.(map[string]any)
			if !isMap {
				c.errorf(file, "inputs.%s はマッピングです", name)
				continue
			}
			if t, ok := sm["type"]; ok && t != "string" && t != "boolean" && t != "number" {
				c.errorf(file, "inputs.%s.type は string / boolean / number のいずれかです", name)
			}
			if r, ok := sm["required"]; ok {
				if _, isBool := r.(bool); !isBool {
					c.errorf(file, "inputs.%s.required は真偽値です", name)
				}
			}
		}
		if hv, ok := d.Header["inputs"]; ok && value.IsStringArray(hv) {
			compareList(c, file, "inputs", value.Strings(hv), value.SortedKeys(im))
		}
	}
	if ov, ok := b["outputs"]; ok {
		om, isMap := ov.(map[string]any)
		if !isMap {
			c.errorf(file, "outputs はマッピングです（値は ${...} 式）")
		}
		for _, k := range value.SortedKeys(om) {
			if _, isStr := om[k].(string); !isStr {
				c.errorf(file, "outputs.%s は文字列（${...} 式）です", k)
			}
			checkTemplate(c, file, "outputs."+k, om[k])
		}
		if hv, ok := d.Header["outputs"]; ok && value.IsStringArray(hv) {
			compareList(c, file, "outputs", value.Strings(hv), value.SortedKeys(om))
		}
	}
	if ws, ok := b["workspace"]; ok {
		if kind == defs.KindStep {
			c.errorf(file, "workspace は workflows/ にだけ指定できます")
		} else if wm, isMap := ws.(map[string]any); !isMap {
			c.errorf(file, "workspace はマッピングです")
		} else {
			for _, k := range value.SortedKeys(wm) {
				if !contains([]string{"project", "name", "base_branch"}, k) {
					c.errorf(file, "workspace.%s は未知の項目です", k)
				} else if _, isStr := wm[k].(string); !isStr {
					c.errorf(file, "workspace.%s は文字列です", k)
				} else {
					checkTemplate(c, file, "workspace."+k, wm[k])
				}
			}
		}
	}
	x.checkSessionDeclarations(c, file, b, kind)
	collectIDs(c, file, b["steps"], map[string]bool{})
	names := sessionNamesOf(b)
	x.checkSteps(c, file, stepsOf(b), "", names)
	// 並列実行の検査は、セッションのワーカーが決まるワークフローから呼び出し先までたどって行う
	if sm, ok := b["sessions"].(map[string]any); ok && kind == defs.KindWorkflow {
		x.checkParallel(c, file, stepsOf(b), func(local string) string {
			if names[local] {
				return local
			}
			return ""
		}, func(g string) string {
			spec, _ := sm[g].(map[string]any)
			w, _ := spec["worker"].(string)
			return w
		}, map[string]bool{})
	}
	// 入力参照の簡易チェック（inputs.xxx が宣言されているか）
	reported := map[string]bool{}
	for _, m := range inputRefRE.FindAllStringSubmatch(d.Text, -1) {
		if !declaredInputs[m[1]] && !reported[m[1]] {
			reported[m[1]] = true
			c.errorf(file, "未宣言の入力 inputs.%s を参照しています", m[1])
		}
	}
}

func compareList(c *Collector, file, label string, header, body []string) {
	h := append([]string(nil), header...)
	sort.Strings(h)
	if strings.Join(h, ",") != strings.Join(body, ",") {
		c.warnf(file, "ヘッダの %s [%s] と本体の %s [%s] が一致しません", label, strings.Join(h, ", "), label, strings.Join(body, ", "))
	}
}

func (x *ctx) checkAgentSpec(c *Collector, file, where string, a any) {
	m, ok := a.(map[string]any)
	cli, _ := m["cli"].(string)
	if !ok || cli == "" {
		c.errorf(file, "%s.cli を指定してください", where)
		return
	}
	for _, k := range []string{"model", "effort"} {
		if v, ok := m[k]; ok {
			if _, isStr := v.(string); !isStr {
				c.errorf(file, "%s.%s は文字列です", where, k)
			}
		}
	}
	adapter := x.cfg.CLIs[cli]
	if adapter == nil {
		c.errorf(file, "%s.cli %q のアダプタが config.yaml の clis にありません", where, cli)
		return
	}
	if effort, _ := m["effort"].(string); effort != "" {
		model, _ := m["model"].(string)
		if reason := adapter.EffortSupport(model, effort); reason != "" {
			c.warnf(file, "%s: %s（effort は無視されます）", where, reason)
		}
	}
}

func (x *ctx) checkPrompts(c *Collector, file, where string, prompts any, present bool) {
	if !present {
		return
	}
	arr, ok := prompts.([]any)
	if !ok {
		c.errorf(file, "%s は配列です", where)
		return
	}
	for i, p := range arr {
		var rel string
		var isFile bool
		switch pv := p.(type) {
		case string:
			rel, isFile = pv, true
		case map[string]any:
			if f, ok := pv["file"].(string); ok {
				rel, isFile = f, true
			} else if _, ok := pv["inline"].(string); !ok {
				c.errorf(file, "%s[%d] はファイルパス、{file: ...}、{inline: ...} のいずれかです", where, i)
			}
		default:
			c.errorf(file, "%s[%d] はファイルパス、{file: ...}、{inline: ...} のいずれかです", where, i)
		}
		if !isFile {
			continue
		}
		clean, err := defs.CleanRel(rel)
		if err != nil {
			c.errorf(file, "%s[%d]: %v", where, i, err)
			continue
		}
		if st, err := x.root.Lstat(clean); err != nil || !st.Mode().IsRegular() {
			c.errorf(file, "%s[%d] のファイル %q がありません（シンボリックリンクは使えません）", where, i, rel)
		}
	}
}

func (x *ctx) validateAgent(c *Collector, d *defs.Definition) {
	checkHeader(c, d, defs.KindAgent)
	file := d.RelPath
	list, ok := d.Body["candidates"].([]any)
	if !ok || len(list) == 0 {
		c.errorf(file, "candidates に 1 件以上の候補を指定してください")
		return
	}
	for i, cand := range list {
		where := fmt.Sprintf("candidates[%d]", i)
		x.checkAgentSpec(c, file, where, cand)
		m, ok := cand.(map[string]any)
		if !ok {
			continue
		}
		if v, ok := m["network_allow_domains"]; ok && !value.IsStringArray(v) {
			c.errorf(file, "%s.network_allow_domains は文字列の配列です", where)
		}
		pv, ok := m["prompts"]
		x.checkPrompts(c, file, where+".prompts", pv, ok)
	}
}

func (x *ctx) validateWorker(c *Collector, d *defs.Definition) {
	checkHeader(c, d, defs.KindWorker)
	b := d.Body
	file := d.RelPath
	switch a := b["agent"].(type) {
	case string:
		id, err := defs.AgentIDFromRef(a)
		if err != nil {
			c.errorf(file, "%v", err)
		} else if x.agents[id] == nil {
			c.errorf(file, "agent %q のエージェント定義（agents/%s.yaml）がありません", a, id)
		}
	case nil:
		c.errorf(file, "agent を指定してください（agents/<id> の参照か、{cli, model, effort} の直接指定）")
	default:
		x.checkAgentSpec(c, file, "agent", a)
	}
	pv, ok := b["prompts"]
	x.checkPrompts(c, file, "prompts", pv, ok)
	if sbv, ok := b["sandbox"]; ok {
		sb, isMap := sbv.(map[string]any)
		if !isMap {
			c.errorf(file, "sandbox はマッピングです")
		}
		for _, k := range value.SortedKeys(sb) {
			v := sb[k]
			switch k {
			case "read_allow", "write_allow", "network_allow_domains", "nono_extends":
				if !value.IsStringArray(v) {
					c.errorf(file, "sandbox.%s は文字列の配列です", k)
				}
			case "secrets_proxy":
				if _, isBool := v.(bool); !isBool {
					c.errorf(file, "sandbox.secrets_proxy は真偽値です")
				}
			case "env":
				em, isMap := v.(map[string]any)
				valid := isMap
				for _, e := range em {
					if _, isStr := e.(string); !isStr {
						valid = false
					}
				}
				if !valid {
					c.errorf(file, "sandbox.env は文字列値のマッピングです")
				}
			default:
				c.errorf(file, "sandbox.%s は未知の項目です", k)
			}
		}
	}
	if cp, ok := b["command_policy"]; ok {
		cm, isMap := cp.(map[string]any)
		if !isMap {
			c.errorf(file, "command_policy はマッピングです")
		}
		if deny, ok := cm["deny_commands"]; ok {
			valid := value.IsStringArray(deny)
			for _, s := range value.Strings(deny) {
				if strings.TrimSpace(s) == "" {
					valid = false
				}
			}
			if !valid {
				c.errorf(file, "command_policy.deny_commands は空でない文字列の配列です")
			} else if err := checkDenyCommands(value.Strings(deny)); err != nil {
				c.errorf(file, "command_policy.deny_commands: %v", err)
			}
		}
	}
	if v, ok := b["allowed_diff_paths"]; ok && v != nil && !value.IsStringArray(v) {
		c.errorf(file, "allowed_diff_paths は文字列の配列です")
	}
	if ov, ok := b["outputs"]; ok && ov != nil {
		om, isMap := ov.(map[string]any)
		if !isMap {
			c.errorf(file, "outputs はマッピングです")
		}
		for _, k := range value.SortedKeys(om) {
			spec, _ := om[k].(map[string]any)
			if spec == nil || !contains(outputTypes, value.Stringify(spec["type"])) {
				c.errorf(file, "outputs.%s.type は %s のいずれかです", k, strings.Join(outputTypes, " / "))
			}
		}
	}
}

// checkCycles は steps/ 同士の呼び出しに循環がないか検査する。
func (x *ctx) checkCycles(c *Collector) {
	edges := map[string][]string{}
	var walk func(nodes []map[string]any, out *[]string)
	walk = func(nodes []map[string]any, out *[]string) {
		for _, n := range nodes {
			if n["type"] == "step" {
				uses, _ := n["uses"].(string)
				if id, err := defs.StepIDFromUses(uses); err == nil {
					*out = append(*out, id)
				}
			}
			if n["type"] == "group" {
				walk(stepsOf(n), out)
			}
		}
	}
	ids := make([]string, 0, len(x.steps))
	for id, d := range x.steps {
		ids = append(ids, id)
		var out []string
		walk(stepsOf(d.Body), &out)
		edges[id] = out
	}
	sort.Strings(ids)
	state := map[string]int{} // 1: visiting, 2: done
	var visit func(id string, trail []string)
	visit = func(id string, trail []string) {
		switch state[id] {
		case 2:
			return
		case 1:
			start := 0
			for i, t := range trail {
				if t == id {
					start = i
				}
			}
			cycle := append(append([]string(nil), trail[start:]...), id)
			c.errorf(x.steps[id].RelPath, "steps/ の呼び出しが循環しています（循環参照）: %s", strings.Join(cycle, " -> "))
			return
		}
		state[id] = 1
		for _, n := range edges[id] {
			if _, ok := edges[n]; ok {
				visit(n, append(append([]string(nil), trail...), id))
			}
		}
		state[id] = 2
	}
	for _, id := range ids {
		visit(id, nil)
	}
}

// All は定義ディレクトリ（root）の全定義を検査する。
func All(root *os.Root, cfg *config.Config) []Issue {
	c := &Collector{}
	x := &ctx{root: root, cfg: cfg}
	load := func(kind defs.Kind) map[string]*defs.Definition {
		out := map[string]*defs.Definition{}
		files, err := defs.ListFiles(root, kind)
		if err != nil {
			c.errorf(kind.Dir(), "%v", err)
			return out
		}
		for _, f := range files {
			data, err := defs.ReadFile(root, f, defs.MaxDefinitionBytes)
			if err != nil {
				c.errorf(f, "%v", err)
				continue
			}
			d, err := defs.ParseDefinition(data, f)
			if err != nil {
				msg := err.Error()
				if de, ok := err.(*defs.Error); ok {
					msg = de.Msg
				}
				c.errorf(f, "%s", msg)
				continue
			}
			if !defs.ValidID(d.Stem()) {
				c.errorf(f, "ファイル名 %q は英数字・.・_・- にしてください", d.Stem())
				continue
			}
			if out[d.Stem()] != nil {
				c.errorf(f, "同じ ID %q の定義が複数あります（.yaml と .yml）", d.Stem())
				continue
			}
			out[d.Stem()] = d
		}
		return out
	}
	x.agents = load(defs.KindAgent)
	x.workers = load(defs.KindWorker)
	x.steps = load(defs.KindStep)
	x.flows = load(defs.KindWorkflow)
	x.stepIDs = map[string]bool{}
	for id := range x.steps {
		x.stepIDs[id] = true
	}
	x.workerID = map[string]bool{}
	for id := range x.workers {
		x.workerID[id] = true
	}
	for _, cli := range sortedAdapterNames(cfg) {
		a := cfg.CLIs[cli]
		for _, p := range a.UnavailablePatterns {
			if _, err := regexp.Compile("(?i)" + p); err != nil {
				c.errorf(config.FileName, "clis.%s.unavailable_patterns の正規表現 %q が不正です: %v", cli, p, err)
			}
		}
		if a.SessionLog != "" && a.SessionLog != "claude-jsonl" && a.SessionLog != "codex-rollout" {
			c.errorf(config.FileName, "clis.%s.session_log は claude-jsonl か codex-rollout です", cli)
		}
		if iso := a.IsolatedConfig; iso != nil {
			if t := iso.TrustWorkspace; t != nil && t.Format != "claude-json" && t.Format != "codex-toml" {
				c.errorf(config.FileName, "clis.%s.isolated_config.trust_workspace.format は claude-json か codex-toml です", cli)
			}
		}
	}
	for _, id := range sortedDefIDs(x.agents) {
		x.validateAgent(c, x.agents[id])
	}
	for _, id := range sortedDefIDs(x.workers) {
		x.validateWorker(c, x.workers[id])
	}
	for _, id := range sortedDefIDs(x.steps) {
		x.validateFlow(c, x.steps[id], defs.KindStep)
	}
	for _, id := range sortedDefIDs(x.flows) {
		x.validateFlow(c, x.flows[id], defs.KindWorkflow)
	}
	x.checkCycles(c)
	return c.Issues
}

func sortedDefIDs(m map[string]*defs.Definition) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func sortedAdapterNames(cfg *config.Config) []string {
	out := make([]string, 0, len(cfg.CLIs))
	for k := range cfg.CLIs {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

var commandRE = regexp.MustCompile(`^[A-Za-z0-9._+-]+$`)
var tokenRE = regexp.MustCompile(`^[A-Za-z0-9._:/=@+-]+$`)

// checkDenyCommands は deny_commands の各ルールがシェルに埋め込める文字だけかを検査する。
func checkDenyCommands(deny []string) error {
	for _, raw := range deny {
		words := strings.Fields(raw)
		if len(words) == 0 || !commandRE.MatchString(words[0]) {
			return fmt.Errorf("%q のコマンド名が不正です", raw)
		}
		for _, t := range words[1:] {
			if !tokenRE.MatchString(t) {
				return fmt.Errorf("%q に使えない文字を含む語 %q があります", raw, t)
			}
		}
	}
	return nil
}
