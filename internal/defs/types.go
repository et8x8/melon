package defs

import (
	"encoding/json"
	"fmt"
	"sort"

	"github.com/et8x8/melon/internal/value"
)

// decodeInto は汎用の値を JSON 経由で構造体へ読み込む（起動前検証を通った定義に使う）。
func decodeInto(rel string, v any, out any) error {
	b, err := json.Marshal(value.Plain(v))
	if err != nil {
		return &Error{File: rel, Msg: err.Error()}
	}
	if err := json.Unmarshal(b, out); err != nil {
		return &Error{File: rel, Msg: "定義の形式が不正です: " + err.Error()}
	}
	return nil
}

// ---------------------------------------------------------------------------
// エージェント定義・ワーカー定義
// ---------------------------------------------------------------------------

// PromptItem は prompts 配列の要素（ファイルパスかインライン文字列）。
type PromptItem struct {
	File   string
	Inline string
	// IsInline はインライン文字列か。
	IsInline bool
}

// UnmarshalJSON は文字列（ファイルパス）・{file}・{inline} を受け付ける。
func (p *PromptItem) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err == nil {
		*p = PromptItem{File: s}
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		return err
	}
	if v, ok := m["inline"].(string); ok {
		*p = PromptItem{Inline: v, IsInline: true}
		return nil
	}
	if v, ok := m["file"].(string); ok {
		*p = PromptItem{File: v}
		return nil
	}
	return fmt.Errorf("prompts の要素はファイルパス、{file: ...}、{inline: ...} のいずれかです")
}

// MarshalJSON は {file} か {inline} の形で書き出す。
func (p PromptItem) MarshalJSON() ([]byte, error) {
	if p.IsInline {
		return json.Marshal(map[string]string{"inline": p.Inline})
	}
	return json.Marshal(map[string]string{"file": p.File})
}

// InlineAgent は単一エージェントの直接指定。
type InlineAgent struct {
	CLI    string `json:"cli"`
	Model  string `json:"model,omitempty"`
	Effort string `json:"effort,omitempty"`
}

// AgentCandidate はエージェント定義の候補 1 件。
type AgentCandidate struct {
	InlineAgent
	NetworkAllowDomains []string     `json:"network_allow_domains,omitempty"`
	Prompts             []PromptItem `json:"prompts,omitempty"`
}

// Agent はエージェント定義（agents/<id>.yaml）。
type Agent struct {
	Def        *Definition      `json:"-"`
	Candidates []AgentCandidate `json:"candidates"`
}

// DecodeAgent はエージェント定義を構造体にする。
func DecodeAgent(d *Definition) (*Agent, error) {
	a := &Agent{}
	if err := decodeInto(d.RelPath, d.Body, a); err != nil {
		return nil, err
	}
	a.Def = d
	return a, nil
}

// AgentSpec はワーカーの agent（`agents/<id>` の参照か、単一の直接指定）。
type AgentSpec struct {
	Ref    string
	Inline *InlineAgent
}

// UnmarshalJSON は文字列（参照）かマッピング（直接指定）を受け付ける。
func (a *AgentSpec) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err == nil {
		*a = AgentSpec{Ref: s}
		return nil
	}
	var in InlineAgent
	if err := json.Unmarshal(b, &in); err != nil {
		return err
	}
	*a = AgentSpec{Inline: &in}
	return nil
}

// MarshalJSON は参照なら文字列、直接指定ならマッピングで書き出す。
func (a AgentSpec) MarshalJSON() ([]byte, error) {
	if a.Inline != nil {
		return json.Marshal(a.Inline)
	}
	return json.Marshal(a.Ref)
}

// WorkerSandbox はワーカーの nono サンドボックス設定。
type WorkerSandbox struct {
	ReadAllow           []string          `json:"read_allow,omitempty"`
	WriteAllow          []string          `json:"write_allow,omitempty"`
	NetworkAllowDomains []string          `json:"network_allow_domains,omitempty"`
	SecretsProxy        bool              `json:"secrets_proxy,omitempty"`
	NonoExtends         []string          `json:"nono_extends,omitempty"`
	Env                 map[string]string `json:"env,omitempty"`
}

// CommandPolicy は PATH ラッパーによるコマンド制限。
type CommandPolicy struct {
	DenyCommands []string `json:"deny_commands,omitempty"`
}

// OutputFieldSpec は構造化戻り値のフィールド定義。
type OutputFieldSpec struct {
	Type        string `json:"type"`
	Description string `json:"description,omitempty"`
	Required    *bool  `json:"required,omitempty"`
}

// IsRequired は必須か（既定は必須）。
func (o OutputFieldSpec) IsRequired() bool { return o.Required == nil || *o.Required }

// Worker はワーカー定義（workers/<id>.yaml）。
type Worker struct {
	Def           *Definition                `json:"-"`
	Agent         AgentSpec                  `json:"agent"`
	Prompts       []PromptItem               `json:"prompts,omitempty"`
	Sandbox       WorkerSandbox              `json:"sandbox"`
	CommandPolicy CommandPolicy              `json:"command_policy"`
	AllowedDiff   *[]string                  `json:"allowed_diff_paths,omitempty"`
	Outputs       map[string]OutputFieldSpec `json:"outputs,omitempty"`
}

// ID はワーカー ID。
func (w *Worker) ID() string { return w.Def.ID() }

// OutputKeys は戻り値のキーを並べて返す。
func (w *Worker) OutputKeys() []string {
	keys := make([]string, 0, len(w.Outputs))
	for k := range w.Outputs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// DecodeWorker はワーカー定義を構造体にする。
func DecodeWorker(d *Definition) (*Worker, error) {
	w := &Worker{}
	if err := decodeInto(d.RelPath, d.Body, w); err != nil {
		return nil, err
	}
	w.Def = d
	return w, nil
}

// ---------------------------------------------------------------------------
// ワークフロー・再利用ステップ定義
// ---------------------------------------------------------------------------

// Action は遷移アクション（next か finish）。
type Action struct {
	Next   string `json:"next,omitempty"`
	Finish string `json:"finish,omitempty"`
}

// Empty は遷移の指定がないか。
func (a Action) Empty() bool { return a.Next == "" && a.Finish == "" }

// CondTransition は transitions 配列の要素。
type CondTransition struct {
	When      string `json:"when,omitempty"`
	IsDefault bool   `json:"-"`
	Action
}

// UnmarshalJSON は `- default:`（値は null かアクション）をキーの有無で判定する。
func (c *CondTransition) UnmarshalJSON(b []byte) error {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		return err
	}
	var out CondTransition
	if raw, ok := m["when"]; ok {
		if err := json.Unmarshal(raw, &out.When); err != nil {
			return err
		}
	}
	if raw, ok := m["default"]; ok {
		out.IsDefault = true
		var inner Action
		if string(raw) != "null" && json.Unmarshal(raw, &inner) == nil && !inner.Empty() {
			out.Action = inner
			*c = out
			return nil
		}
	}
	if raw, ok := m["next"]; ok {
		if err := json.Unmarshal(raw, &out.Next); err != nil {
			return err
		}
	}
	if raw, ok := m["finish"]; ok {
		if err := json.Unmarshal(raw, &out.Finish); err != nil {
			return err
		}
	}
	*c = out
	return nil
}

// MarshalJSON は default を null のキーとして書き出す。
func (c CondTransition) MarshalJSON() ([]byte, error) {
	m := map[string]any{}
	if c.When != "" {
		m["when"] = c.When
	}
	if c.IsDefault {
		m["default"] = nil
	}
	if c.Next != "" {
		m["next"] = c.Next
	}
	if c.Finish != "" {
		m["finish"] = c.Finish
	}
	return json.Marshal(m)
}

// CommandSandbox は command ステップの sandbox の詳細設定。
type CommandSandbox struct {
	ReadAllow           []string `json:"read_allow,omitempty"`
	WriteAllow          []string `json:"write_allow,omitempty"`
	NetworkAllowDomains []string `json:"network_allow_domains,omitempty"`
	NonoExtends         []string `json:"nono_extends,omitempty"`
	// WriteAllowSet は write_allow が指定されたか（未指定なら worktree を書き込み可にする）。
	WriteAllowSet bool `json:"-"`
}

// SandboxSpec は command ステップの sandbox（true / false / 詳細設定）。
type SandboxSpec struct {
	Enabled bool
	Spec    CommandSandbox
}

// UnmarshalJSON は真偽値かマッピングを受け付ける。
func (s *SandboxSpec) UnmarshalJSON(b []byte) error {
	var on bool
	if err := json.Unmarshal(b, &on); err == nil {
		*s = SandboxSpec{Enabled: on}
		return nil
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		return err
	}
	var spec CommandSandbox
	if err := json.Unmarshal(b, &spec); err != nil {
		return err
	}
	_, spec.WriteAllowSet = m["write_allow"]
	*s = SandboxSpec{Enabled: true, Spec: spec}
	return nil
}

// MarshalJSON は無効なら false、既定なら true、詳細設定ならマッピングで書き出す。
func (s SandboxSpec) MarshalJSON() ([]byte, error) {
	if !s.Enabled {
		return []byte("false"), nil
	}
	return json.Marshal(s.Spec)
}

// Step はステップ定義（全種別のパラメータをまとめて持つ）。
type Step struct {
	ID          string           `json:"id"`
	Type        string           `json:"type"`
	Description string           `json:"description,omitempty"`
	When        any              `json:"when,omitempty"`
	OnSuccess   *Action          `json:"on_success,omitempty"`
	OnFailure   *Action          `json:"on_failure,omitempty"`
	Transitions []CondTransition `json:"transitions,omitempty"`

	// worker / session
	Session        string   `json:"session,omitempty"`
	Prompt         string   `json:"prompt,omitempty"`
	CountAsRetry   *bool    `json:"count_as_retry,omitempty"`
	TimeoutMinutes *float64 `json:"timeout_minutes,omitempty"`
	ActionName     string   `json:"action,omitempty"`

	// command
	Cmd            string         `json:"cmd,omitempty"`
	Sandbox        *SandboxSpec   `json:"sandbox,omitempty"`
	Env            map[string]any `json:"env,omitempty"`
	Cwd            string         `json:"cwd,omitempty"`
	TimeoutSeconds *float64       `json:"timeout_seconds,omitempty"`

	// step
	Uses       string            `json:"uses,omitempty"`
	With       map[string]any    `json:"with,omitempty"`
	Sessions   map[string]string `json:"sessions,omitempty"`
	MaxRetries *int              `json:"max_retries,omitempty"`

	// group
	Execution       string  `json:"execution,omitempty"`
	Steps           []*Step `json:"steps,omitempty"`
	OnAllSucceeded  *Action `json:"on_all_succeeded,omitempty"`
	OnSomeSucceeded *Action `json:"on_some_succeeded,omitempty"`
	OnAllFailed     *Action `json:"on_all_failed,omitempty"`

	// human_approval
	Message string `json:"message,omitempty"`
}

// InputSpec は入力パラメータ定義。
type InputSpec struct {
	Type        string `json:"type,omitempty"`
	Required    bool   `json:"required,omitempty"`
	Default     any    `json:"default,omitempty"`
	HasDefault  bool   `json:"-"`
	Description string `json:"description,omitempty"`
}

// UnmarshalJSON は default キーの有無を記録する。
func (s *InputSpec) UnmarshalJSON(b []byte) error {
	type plain InputSpec
	var p plain
	if err := json.Unmarshal(b, &p); err != nil {
		return err
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		return err
	}
	raw, ok := m["default"]
	p.HasDefault = ok && string(raw) != "null"
	*s = InputSpec(p)
	return nil
}

// SessionSpec は workflows/ の sessions.<名前>。
type SessionSpec struct {
	Worker     string `json:"worker"`
	Model      string `json:"model,omitempty"`
	Effort     string `json:"effort,omitempty"`
	MaxRetries *int   `json:"max_retries,omitempty"`
}

// WorkspaceSpec は worktree の準備方法。
type WorkspaceSpec struct {
	Project    string `json:"project,omitempty"`
	Name       string `json:"name,omitempty"`
	BaseBranch string `json:"base_branch,omitempty"`
}

// Flow はワークフロー・再利用ステップ定義。
type Flow struct {
	Def    *Definition `json:"-"`
	Kind   Kind        `json:"-"`
	Model  string      `json:"model,omitempty"`
	Effort string      `json:"effort,omitempty"`
	// SessionSpecs は workflows/ の sessions（名前 → 実体）。
	SessionSpecs map[string]SessionSpec `json:"-"`
	// RequiredSessions は steps/ の sessions（要求するセッション名）。
	RequiredSessions []string              `json:"-"`
	MaxSteps         *int                  `json:"max_steps,omitempty"`
	Inputs           map[string]*InputSpec `json:"inputs,omitempty"`
	Outputs          map[string]string     `json:"outputs,omitempty"`
	Workspace        *WorkspaceSpec        `json:"workspace,omitempty"`
	Steps            []*Step               `json:"steps"`
}

// DecodeFlow はワークフロー・再利用ステップ定義を構造体にする（kind はヘッダから決める）。
func DecodeFlow(d *Definition) (*Flow, error) {
	body := map[string]any{}
	for k, v := range d.Body {
		if k != "sessions" {
			body[k] = v
		}
	}
	f := &Flow{}
	if err := decodeInto(d.RelPath, body, f); err != nil {
		return nil, err
	}
	f.Def = d
	if k, _ := d.Header["kind"].(string); k == string(KindStep) {
		f.Kind = KindStep
	} else {
		f.Kind = KindWorkflow
	}
	switch s := d.Body["sessions"].(type) {
	case []any:
		f.RequiredSessions = value.Strings(s)
	case map[string]any:
		f.SessionSpecs = map[string]SessionSpec{}
		if err := decodeInto(d.RelPath, s, &f.SessionSpecs); err != nil {
			return nil, err
		}
	}
	return f, nil
}

// InputNames は入力パラメータ名を並べて返す。
func (f *Flow) InputNames() []string {
	keys := make([]string, 0, len(f.Inputs))
	for k := range f.Inputs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// SessionNames はこのファイルで使えるセッション名（workflow: sessions のキー、step: 要求の一覧）。
func (f *Flow) SessionNames() []string {
	if f.Kind == KindStep {
		return append([]string(nil), f.RequiredSessions...)
	}
	keys := make([]string, 0, len(f.SessionSpecs))
	for k := range f.SessionSpecs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// CollectSteps はステップ（group の子を含む）を ID で引ける表にする。
func CollectSteps(steps []*Step, into map[string]*Step) {
	for _, s := range steps {
		into[s.ID] = s
		if s.Type == "group" {
			CollectSteps(s.Steps, into)
		}
	}
}
