package defs

import "fmt"

// Candidate は、エージェント候補を 1 つに決めたワーカー。
type Candidate struct {
	// Index は候補リスト内の位置（0 始まり）。
	Index int
	// AgentID は参照したエージェント定義の ID（直接指定なら空）。
	AgentID   string
	Candidate AgentCandidate
	// Worker は、この候補で起動するワーカー（agent はインライン、prompts と通信先は候補の分を統合済み）。
	Worker *Worker
}

// ResolveCandidates はワーカーの候補リストを優先順に返す（直接指定なら 1 件）。
func ResolveCandidates(r *Repo, w *Worker) ([]Candidate, error) {
	if w.Agent.Inline != nil {
		c := AgentCandidate{InlineAgent: *w.Agent.Inline}
		return []Candidate{{Index: 0, Candidate: c, Worker: workerFor(w, c)}}, nil
	}
	if w.Agent.Ref == "" {
		return nil, fmt.Errorf("%s: agent の指定がありません", w.Def.RelPath)
	}
	id, err := AgentIDFromRef(w.Agent.Ref)
	if err != nil {
		return nil, err
	}
	a, err := r.Agent(id)
	if err != nil {
		return nil, err
	}
	if len(a.Candidates) == 0 {
		return nil, fmt.Errorf("%s: candidates が空です", a.Def.RelPath)
	}
	out := make([]Candidate, len(a.Candidates))
	for i, c := range a.Candidates {
		out[i] = Candidate{Index: i, AgentID: id, Candidate: c, Worker: workerFor(w, c)}
	}
	return out, nil
}

// workerFor は候補を当てはめたワーカー定義を作る（元の定義は変更しない）。
func workerFor(w *Worker, c AgentCandidate) *Worker {
	cp := *w
	in := c.InlineAgent
	cp.Agent = AgentSpec{Inline: &in}
	cp.Prompts = append(append([]PromptItem(nil), w.Prompts...), c.Prompts...)
	if len(c.NetworkAllowDomains) > 0 {
		sb := w.Sandbox
		sb.NetworkAllowDomains = Union(w.Sandbox.NetworkAllowDomains, c.NetworkAllowDomains)
		cp.Sandbox = sb
	}
	return &cp
}

// OverrideFor は、sessions / workflow で上書きした model・effort をこの候補に使うかを返す。
// 先頭の候補にだけ使う。2 番目以降の候補は、同じ CLI でも候補自身の値を使う。
func OverrideFor(index int, model, effort string) (string, string) {
	if index == 0 {
		return model, effort
	}
	return "", ""
}

// Union は重複を除いて順に連結する。
func Union(lists ...[]string) []string {
	seen := map[string]bool{}
	var out []string
	for _, l := range lists {
		for _, s := range l {
			if !seen[s] {
				seen[s] = true
				out = append(out, s)
			}
		}
	}
	return out
}
