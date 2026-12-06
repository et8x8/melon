// Package html は、ワークフロー／ステップ定義からチャット確認用の縦に流れる HTML を生成する。
package html

import (
	"fmt"
	stdhtml "html"
	"sort"
	"strings"

	"github.com/et8x8/melon/internal/defs"
	"github.com/et8x8/melon/internal/value"
)

// Options は生成のオプション。
type Options struct {
	// InputValues は入力パラメータの指定値（確認用に表示する）。
	InputValues map[string]any
	// ExpandDepth は再利用ステップの中身を展開する深さ（0 で展開しない）。
	ExpandDepth int
}

func esc(v any) string {
	s, ok := v.(string)
	if !ok {
		s = value.JSON(v, false)
	}
	return stdhtml.EscapeString(s)
}

var typeLabel = map[string]string{
	"worker":         "ワーカー",
	"command":        "コマンド",
	"step":           "再利用ステップ",
	"group":          "入れ子",
	"session":        "セッション制御",
	"human_approval": "人間承認",
}

func indexOf(list []string, s string) int {
	for i, x := range list {
		if x == s {
			return i
		}
	}
	return -1
}

// actionText は遷移先の表示。finishScope は finish で終わる範囲（順次の group の子なら "group を"）。
func actionText(a *defs.Action, order []string, from, prefix, finishScope string) string {
	if a == nil {
		return ""
	}
	switch {
	case a.Finish == "success":
		return `<span class="fin ok">` + finishScope + `成功終了</span>`
	case a.Finish == "failure":
		return `<span class="fin ng">` + finishScope + `失敗終了</span>`
	case a.Next != "":
		back := indexOf(order, a.Next) <= indexOf(order, from)
		cls, label := "jump", "→ "
		if back {
			cls, label = "jump back", "↩ 差し戻し: "
		}
		return fmt.Sprintf(`<a class="%s" href="#s-%s">%s%s</a>`, cls, esc(prefix+a.Next), label, esc(a.Next))
	}
	return ""
}

// fallbackFlow は遷移を指定していないときの既定の遷移先（HTML）。
type fallbackFlow struct {
	success, failure string
	// finishScope は finish で終わる範囲の表示（順次の group の子なら "group を"）
	finishScope string
}

// topFallback は、ワークフロー・再利用ステップの最上位のステップの既定（成功なら次のステップ、末尾なら成功終了。失敗なら失敗終了）。
func topFallback(n *defs.Step, order []string, prefix string) fallbackFlow {
	f := fallbackFlow{success: `<span class="fin ok">成功終了</span>`, failure: `<span class="fin ng">失敗終了</span>`}
	if i := indexOf(order, n.ID); i >= 0 && i+1 < len(order) {
		f.success = actionText(&defs.Action{Next: order[i+1]}, order, n.ID, prefix, "")
	}
	return f
}

// groupChildFallback は、順次の group の子の既定（成功・失敗にかかわらず次の子へ。末尾の子なら group の集約へ）。
func groupChildFallback(n *defs.Step, order []string, prefix string) fallbackFlow {
	f := fallbackFlow{success: "group の集約へ", failure: "group の集約へ（失敗しても続行）", finishScope: "group を"}
	if i := indexOf(order, n.ID); i >= 0 && i+1 < len(order) {
		next := actionText(&defs.Action{Next: order[i+1]}, order, n.ID, prefix, "")
		f.success, f.failure = next, next+"（失敗しても続行）"
	}
	return f
}

// transitionsHTML は遷移の表を作る。エンジンの遷移の選び方（group の集約 → transitions → on_success / on_failure → 既定）に合わせ、
// 指定していない側の既定の遷移も必ず表示する（既定であることを示す）。when が偽でスキップしたステップは成功と同じ経路をたどる。
func transitionsHTML(n *defs.Step, order []string, prefix string, fb fallbackFlow) string {
	var rows []string
	row := func(cond, text string) {
		rows = append(rows, fmt.Sprintf("<tr><th>%s</th><td>%s</td></tr>", cond, text))
	}
	byDefault := func(text string) string { return text + " " + muted("（既定）") }
	pick := func(a *defs.Action, def string) string {
		if t := actionText(a, order, n.ID, prefix, fb.finishScope); t != "" {
			return t
		}
		return byDefault(def)
	}
	inChild := fb.finishScope != ""
	successParts := []string{"成功"}
	showFailure := true
	if n.Type == "group" {
		// 集約分岐がなければ、最上位の group は失敗終了。順次の group の子 group は、失敗として下の遷移に従う
		failThrough := false
		for _, agg := range []struct {
			label string
			a     *defs.Action
		}{{"一部成功", n.OnSomeSucceeded}, {"全て失敗", n.OnAllFailed}} {
			switch {
			case agg.a != nil:
				row(agg.label, pick(agg.a, ""))
			case inChild:
				row(agg.label, muted("失敗として下の遷移に従う"))
				failThrough = true
			default:
				row(agg.label, byDefault(fb.failure))
			}
		}
		successParts = nil
		if n.OnAllSucceeded != nil {
			row("全て成功", pick(n.OnAllSucceeded, ""))
		} else {
			successParts = append(successParts, "全て成功")
		}
		showFailure = failThrough
	}
	if n.When != nil {
		successParts = append(successParts, "スキップ時")
	}
	if len(successParts) == 0 && !showFailure {
		return `<table class="tr">` + strings.Join(rows, "") + "</table>"
	}
	hasDefault := false
	for _, t := range n.Transitions {
		a := t.Action
		if t.IsDefault {
			row("上記以外", pick(&a, ""))
			hasDefault = true
			break
		}
		row("<code>"+esc(t.When)+"</code>", pick(&a, ""))
	}
	if !hasDefault {
		success, failure := strings.Join(successParts, "・"), "失敗"
		if len(n.Transitions) > 0 {
			success, failure = "上記以外で"+success, "上記以外で失敗"
		}
		if len(successParts) > 0 {
			row(success, pick(n.OnSuccess, fb.success))
		}
		if showFailure {
			row(failure, pick(n.OnFailure, fb.failure))
		}
	}
	return `<table class="tr">` + strings.Join(rows, "") + "</table>"
}

// sessionView は表示中のファイルのセッション名の解決（ワークフローから展開した場合だけ、ワーカーまで分かる）。
type sessionView struct {
	specs  map[string]defs.SessionSpec
	bind   func(string) string
	model  string
	effort string
}

func muted(s string) string { return `<span class="muted">` + s + `</span>` }

func paramRows(n *defs.Step, repo *defs.Repo, view sessionView) string {
	type row struct{ k, v string }
	var rows []row
	if n.Description != "" {
		rows = append(rows, row{"説明", esc(n.Description)})
	}
	if n.When != nil {
		rows = append(rows, row{"実行条件", "<code>" + esc(value.Stringify(n.When)) + "</code>"})
	}
	if n.Type == "worker" || n.Type == "session" {
		g := view.bind(n.Session)
		v := esc(n.Session)
		if g != "" && g != n.Session {
			v += " " + muted("→ "+esc(g))
		}
		rows = append(rows, row{"セッション", v})
		if n.Type == "session" {
			if n.ActionName == "clear" {
				rows = append(rows, row{"操作", "会話をクリア"})
			} else {
				rows = append(rows, row{"操作", "会話を圧縮（引き継ぎメモを作ってリセット）"})
			}
		}
	}
	if n.Type == "worker" {
		g := view.bind(n.Session)
		spec, hasSpec := view.specs[g]
		workerID := spec.Worker
		var workerModel, workerEffort, cli, agentRef string
		var fallbacks []string
		if workerID != "" {
			w, err := repo.Worker(workerID)
			var cands []defs.Candidate
			if err == nil {
				cands, err = defs.ResolveCandidates(repo, w)
			}
			if err != nil {
				cli = "（定義が見つかりません）"
			} else {
				first := cands[0].Candidate
				workerModel, workerEffort, cli = first.Model, first.Effort, first.CLI
				agentRef = w.Agent.Ref
				for _, c := range cands[1:] {
					var parts []string
					for _, p := range []string{c.Candidate.CLI, c.Candidate.Model, c.Candidate.Effort} {
						if p != "" {
							parts = append(parts, p)
						}
					}
					fallbacks = append(fallbacks, strings.Join(parts, " / "))
				}
			}
			rows = append(rows, row{"ワーカー", esc(workerID) + " " + muted("("+esc(cli)+")")})
		} else if view.specs == nil {
			rows = append(rows, row{"ワーカー", muted("呼び出し元のワークフローの sessions で決まる")})
		}
		if agentRef != "" {
			rows = append(rows, row{"エージェント", esc(agentRef)})
		}
		if len(fallbacks) > 0 {
			var fs []string
			for i, f := range fallbacks {
				fs = append(fs, fmt.Sprintf("%d. %s", i+2, esc(f)))
			}
			rows = append(rows, row{"フォールバック", strings.Join(fs, "<br>")})
		}
		if view.specs != nil {
			src := func(sessionV, wfV, agentV string) string {
				switch {
				case sessionV != "":
					return esc(sessionV) + " " + muted("sessions 指定")
				case wfV != "":
					return esc(wfV) + " " + muted("workflow 指定")
				case agentV != "":
					if agentRef != "" {
						return esc(agentV) + " " + muted("エージェント既定")
					}
					return esc(agentV) + " " + muted("worker 既定")
				}
				return muted("CLI 既定")
			}
			rows = append(rows, row{"model", src(spec.Model, view.model, workerModel)}, row{"effort", src(spec.Effort, view.effort, workerEffort)})
			if hasSpec && spec.MaxRetries != nil {
				rows = append(rows, row{"差し戻し上限", fmt.Sprintf("%d 回（セッション）", *spec.MaxRetries)})
			}
		}
		if n.CountAsRetry != nil && !*n.CountAsRetry {
			rows = append(rows, row{"差し戻し", "数えない（追加指示）"})
		}
		if n.Prompt != "" {
			rows = append(rows, row{"指示", "<pre>" + esc(n.Prompt) + "</pre>"})
		}
	}
	if n.Type == "command" {
		rows = append(rows, row{"コマンド", "<pre>" + esc(n.Cmd) + "</pre>"})
		if n.Sandbox != nil && n.Sandbox.Enabled {
			rows = append(rows, row{"サンドボックス", "あり（nono）"})
		}
		if n.TimeoutSeconds != nil {
			rows = append(rows, row{"タイムアウト", value.FormatNumber(*n.TimeoutSeconds) + " 秒"})
		}
	}
	if n.Type == "step" {
		rows = append(rows, row{"呼び出し", esc(n.Uses)})
		if n.MaxRetries != nil {
			rows = append(rows, row{"差し戻し上限", fmt.Sprintf("%d 回", *n.MaxRetries)})
		}
		for _, k := range sortedStrKeys(n.Sessions) {
			rows = append(rows, row{"セッション " + esc(k), "→ " + esc(n.Sessions[k])})
		}
		for _, k := range value.SortedKeys(n.With) {
			rows = append(rows, row{"入力 " + esc(k), "<code>" + esc(value.Stringify(n.With[k])) + "</code>"})
		}
	}
	if n.Type == "group" {
		if n.Execution == "parallel" {
			rows = append(rows, row{"実行方式", "並列"})
		} else {
			rows = append(rows, row{"実行方式", "順次"})
		}
	}
	if n.Type == "human_approval" {
		rows = append(rows, row{"確認内容", esc(n.Message)})
	}
	if len(rows) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString(`<table class="kv">`)
	for _, r := range rows {
		fmt.Fprintf(&b, "<tr><th>%s</th><td>%s</td></tr>", r.k, r.v)
	}
	b.WriteString("</table>")
	return b.String()
}

func sortedStrKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

type renderer struct {
	repo     *defs.Repo
	maxDepth int
}

// node は 1 つのステップを描画する。parentExec は親の group の実行方式（最上位なら空、sequential / parallel）。
func (r *renderer) node(n *defs.Step, order []string, view sessionView, depth int, trail []string, parentExec string, prefix string) string {
	var b strings.Builder
	label := typeLabel[n.Type]
	if label == "" {
		label = esc(n.Type)
	}
	fmt.Fprintf(&b, `<section class="card t-%s" id="s-%s">`, esc(n.Type), esc(prefix+n.ID))
	fmt.Fprintf(&b, `<header><span class="badge">%s</span><h3>%s</h3></header>`, label, esc(n.ID))
	b.WriteString(paramRows(n, r.repo, view))
	if n.Type == "group" && len(n.Steps) > 0 {
		childOrder := make([]string, len(n.Steps))
		for i, c := range n.Steps {
			childOrder[i] = c.ID
		}
		cls := "sequential"
		if n.Execution == "parallel" {
			cls = "parallel"
		}
		fmt.Fprintf(&b, `<div class="children %s">`, cls)
		for _, c := range n.Steps {
			b.WriteString(r.node(c, childOrder, view, depth, trail, cls, prefix))
		}
		b.WriteString("</div>")
	}
	if n.Type == "step" && n.Uses != "" && depth < r.maxDepth {
		id, err := defs.StepIDFromUses(n.Uses)
		if err == nil && indexOf(trail, id) < 0 {
			if f, err := r.repo.Step(id); err == nil {
				child := view
				parent := view.bind
				m := n.Sessions
				child.bind = func(local string) string {
					if v, ok := m[local]; ok {
						return parent(v)
					}
					return parent(local)
				}
				name, _ := f.Def.Header["name"].(string)
				if name == "" {
					name = id
				}
				ms := "既定"
				if f.MaxSteps != nil {
					ms = fmt.Sprint(*f.MaxSteps)
				}
				fmt.Fprintf(&b, `<details class="sub"><summary>%s の中身（max_steps: %s）</summary>%s</details>`,
					esc(name), ms, r.steps(f, child, depth+1, append(append([]string(nil), trail...), id), prefix+n.ID+"--"))
			} else {
				b.WriteString(`<p class="warn">呼び出し先の定義を読めません</p>`)
			}
		}
	}
	switch parentExec {
	case "":
		b.WriteString(transitionsHTML(n, order, prefix, topFallback(n, order, prefix)))
	case "sequential":
		b.WriteString(transitionsHTML(n, order, prefix, groupChildFallback(n, order, prefix)))
	}
	b.WriteString("</section>")
	return b.String()
}

func (r *renderer) steps(f *defs.Flow, view sessionView, depth int, trail []string, prefix string) string {
	order := make([]string, len(f.Steps))
	for i, s := range f.Steps {
		order[i] = s.ID
	}
	var b strings.Builder
	b.WriteString(`<div class="flow">`)
	for i, s := range f.Steps {
		if i > 0 {
			b.WriteString(`<div class="arrow" aria-hidden="true">↓</div>`)
		}
		b.WriteString(r.node(s, order, view, depth, trail, "", prefix))
	}
	b.WriteString("</div>")
	return b.String()
}

// Render はワークフロー（またはステップ）の確認用 HTML を返す。
func Render(repo *defs.Repo, f *defs.Flow, opts Options) string {
	h := f.Def.Header
	id := f.Def.ID()
	title, _ := h["name"].(string)
	if title == "" {
		title = id
	}
	desc, _ := h["description"].(string)
	values := opts.InputValues
	if values == nil {
		values = map[string]any{}
	}
	var inputRows strings.Builder
	for _, name := range f.InputNames() {
		s := f.Inputs[name]
		if s == nil {
			s = &defs.InputSpec{}
		}
		v, has := values[name]
		if !has && s.HasDefault {
			v = s.Default
		}
		missing := !has && !s.HasDefault && s.Required
		req := "任意"
		if s.Required {
			req = "必須"
		}
		var cell string
		switch {
		case !has && !s.HasDefault:
			if missing {
				cell = "未指定"
			} else {
				cell = "—"
			}
		default:
			cell = "<code>" + esc(value.Stringify(v)) + "</code>"
			if !has {
				cell += " " + muted("既定値")
			}
		}
		cls := ""
		if missing {
			cls = ` class="missing"`
		}
		fmt.Fprintf(&inputRows, "<tr%s><th>%s</th><td>%s</td><td>%s</td><td>%s</td></tr>", cls, esc(name), req, cell, esc(s.Description))
	}
	kindLabel := "ワークフロー"
	if f.Kind == defs.KindStep {
		kindLabel = "再利用ステップ"
	}
	orNone := func(s string) string {
		if s == "" {
			return "（未指定）"
		}
		return s
	}
	ms := "既定"
	if f.MaxSteps != nil {
		ms = fmt.Sprint(*f.MaxSteps)
	}
	meta := [][2]string{
		{"種別", kindLabel},
		{"定義", esc(f.Def.RelPath)},
		{"model", esc(orNone(f.Model))},
		{"effort", esc(orNone(f.Effort))},
		{"上限ステップ数", ms},
	}
	if f.Workspace != nil && f.Workspace.Project != "" {
		meta = append(meta, [2]string{"対象プロジェクト", "<code>" + esc(f.Workspace.Project) + "</code>"})
	}
	var sessionRows string
	if f.Kind == defs.KindStep {
		if len(f.RequiredSessions) > 0 {
			var b strings.Builder
			b.WriteString(`<table class="inputs"><tr><th>名前</th><th colspan="4">呼び出し元のワークフローの sessions で割り当てる</th></tr>`)
			for _, n := range f.RequiredSessions {
				fmt.Fprintf(&b, `<tr><th>%s</th><td colspan="4">%s</td></tr>`, esc(n), muted("要求"))
			}
			b.WriteString("</table>")
			sessionRows = b.String()
		}
	} else if len(f.SessionSpecs) > 0 {
		pick := func(own, wf string) string {
			switch {
			case own != "":
				return "<code>" + esc(own) + "</code>"
			case wf != "":
				return "<code>" + esc(wf) + "</code> " + muted("workflow 既定")
			}
			return muted("エージェント定義の既定")
		}
		var b strings.Builder
		b.WriteString(`<table class="inputs"><tr><th>名前</th><th>ワーカー</th><th>model</th><th>effort</th><th>max_retries</th></tr>`)
		for _, n := range f.SessionNames() {
			sp := f.SessionSpecs[n]
			mr := muted("指定なし（max_steps まで）")
			if sp.MaxRetries != nil {
				mr = fmt.Sprint(*sp.MaxRetries)
			}
			fmt.Fprintf(&b, "<tr><th>%s</th><td><code>%s</code></td><td>%s</td><td>%s</td><td>%s</td></tr>", esc(n), esc(sp.Worker), pick(sp.Model, f.Model), pick(sp.Effort, f.Effort), mr)
		}
		b.WriteString("</table>")
		sessionRows = b.String()
	}
	view := sessionView{bind: func(s string) string { return s }, model: f.Model, effort: f.Effort}
	if f.Kind == defs.KindWorkflow {
		view.specs = f.SessionSpecs
		if view.specs == nil {
			view.specs = map[string]defs.SessionSpec{}
		}
	}
	r := &renderer{repo: repo, maxDepth: opts.ExpandDepth}

	var b strings.Builder
	b.WriteString("<!doctype html>\n<html lang=\"ja\">\n<head>\n<meta charset=\"utf-8\">\n<meta name=\"viewport\" content=\"width=device-width, initial-scale=1\">\n")
	fmt.Fprintf(&b, "<title>%s</title>\n<style>\n%s</style>\n</head>\n<body>\n<main>\n", esc(title), css)
	fmt.Fprintf(&b, "<h1>%s</h1>\n<p class=\"desc\">%s</p>\n", esc(title), esc(desc))
	if tags := value.Strings(h["tags"]); len(tags) > 0 {
		b.WriteString(`<div class="tags">`)
		for _, t := range tags {
			b.WriteString("<span>" + esc(t) + "</span>")
		}
		b.WriteString("</div>\n")
	}
	b.WriteString(`<table class="meta">`)
	for _, m := range meta {
		fmt.Fprintf(&b, "<tr><th>%s</th><td>%s</td></tr>", m[0], m[1])
	}
	b.WriteString("</table>\n")
	if sessionRows != "" {
		b.WriteString("<h2>セッション</h2>\n" + sessionRows + "\n")
	}
	b.WriteString("<h2>入力パラメータ</h2>\n")
	if inputRows.Len() > 0 {
		b.WriteString(`<table class="inputs"><tr><th>名前</th><th>必須</th><th>値</th><th>説明</th></tr>` + inputRows.String() + "</table>\n")
	} else {
		b.WriteString(`<p class="muted">入力パラメータはありません</p>` + "\n")
	}
	b.WriteString("<h2>フロー</h2>\n")
	b.WriteString(r.steps(f, view, 0, []string{id}, ""))
	b.WriteString("\n<p class=\"legend\">↓ は既定の順序（成功時に次へ進み、失敗時は失敗終了）。↩ は前のステップへの差し戻し。model / effort はワークフローの sessions → workflow → エージェント定義の順に適用される（sessions / workflow の指定はエージェント定義の先頭の候補にだけ使う）。</p>\n")
	b.WriteString("</main>\n</body>\n</html>\n")
	return b.String()
}

const css = `:root{--bg:#f7f7f5;--card:#fff;--fg:#1f2328;--muted:#6b7280;--line:#d8dadf;--accent:#2563eb;--ok:#15803d;--ng:#b91c1c;--warn:#b45309;--code:#f0f1f3;
--worker:#7c3aed;--command:#0f766e;--step:#2563eb;--group:#6b7280;--human_approval:#b45309;--session:#be185d}
@media (prefers-color-scheme: dark){:root:not([data-theme="light"]){--bg:#16181d;--card:#1f2228;--fg:#e6e8eb;--muted:#9aa1ab;--line:#353a43;--accent:#7aa2ff;--ok:#4ade80;--ng:#f87171;--warn:#fbbf24;--code:#2a2e36;
--worker:#a78bfa;--command:#2dd4bf;--step:#7aa2ff;--group:#9aa1ab;--human_approval:#fbbf24;--session:#f472b6}}
:root[data-theme="dark"]{--bg:#16181d;--card:#1f2228;--fg:#e6e8eb;--muted:#9aa1ab;--line:#353a43;--accent:#7aa2ff;--ok:#4ade80;--ng:#f87171;--warn:#fbbf24;--code:#2a2e36;
--worker:#a78bfa;--command:#2dd4bf;--step:#7aa2ff;--group:#9aa1ab;--human_approval:#fbbf24;--session:#f472b6}
*{box-sizing:border-box}
body{margin:0;background:var(--bg);color:var(--fg);font:15px/1.6 system-ui,-apple-system,"Hiragino Sans","Noto Sans JP",sans-serif}
main{max-width:760px;margin:0 auto;padding:24px 16px 48px}
h1{font-size:1.4rem;margin:0 0 4px}h2{font-size:1.05rem;margin:28px 0 10px}h3{font-size:1rem;margin:0}
p.desc{color:var(--muted);margin:0 0 12px}
.tags span{display:inline-block;border:1px solid var(--line);border-radius:999px;padding:0 8px;margin:0 4px 4px 0;font-size:.8rem;color:var(--muted)}
table{border-collapse:collapse;width:100%}
.meta th,.inputs th,.kv th,.tr th{text-align:left;font-weight:600;color:var(--muted);white-space:nowrap;vertical-align:top;padding:3px 12px 3px 0;font-size:.85rem}
.meta td,.inputs td,.kv td,.tr td{padding:3px 0;vertical-align:top;word-break:break-word}
.inputs{background:var(--card);border:1px solid var(--line);border-radius:8px}
.inputs th,.inputs td{padding:6px 10px;border-bottom:1px solid var(--line)}
.inputs tr.missing td,.inputs tr.missing th{color:var(--ng)}
.flow{display:flex;flex-direction:column;align-items:stretch}
.arrow{text-align:center;color:var(--muted);font-size:1.2rem;line-height:1.6}
.card{background:var(--card);border:1px solid var(--line);border-left:4px solid var(--c,var(--accent));border-radius:8px;padding:10px 12px;scroll-margin-top:12px}
.card:target{outline:2px solid var(--accent)}
.card header{display:flex;gap:8px;align-items:center;margin-bottom:6px}
.badge{font-size:.75rem;color:#fff;background:var(--c,var(--accent));border-radius:4px;padding:1px 6px}
.t-worker{--c:var(--worker)}.t-command{--c:var(--command)}.t-step{--c:var(--step)}.t-group{--c:var(--group)}.t-human_approval{--c:var(--human_approval)}.t-session{--c:var(--session)}
.tr{margin-top:6px;border-top:1px dashed var(--line)}
.children{display:grid;gap:8px;margin:8px 0}
.children.parallel{grid-template-columns:repeat(auto-fit,minmax(200px,1fr))}
pre,code{font-family:ui-monospace,SFMono-Regular,Menlo,monospace;font-size:.85rem;background:var(--code);border-radius:4px}
code{padding:0 4px}pre{margin:0;padding:6px 8px;white-space:pre-wrap;word-break:break-word}
.muted{color:var(--muted);font-size:.8rem}
.fin.ok{color:var(--ok);font-weight:600}.fin.ng{color:var(--ng);font-weight:600}
a.jump{color:var(--accent);text-decoration:none}a.jump.back{color:var(--warn);font-weight:600}
details.sub{margin-top:8px;border:1px dashed var(--line);border-radius:6px;padding:6px 8px}
details.sub summary{cursor:pointer;color:var(--muted);font-size:.9rem}
.warn{color:var(--warn)}
.legend{color:var(--muted);font-size:.8rem;margin-top:24px}
`
