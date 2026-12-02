// Package engine はワークフロー実行エンジン。状態遷移・入れ子（group）・再利用ステップ呼び出し・差し戻し上限・上限ステップ数を制御する。
// 各ステップ実行は実行キーで状態ファイルへ記録し、中断後は記録を再生して続きから再開する。
//
// 並行性: Store.Mu を「実行の権利」として扱う。エンジンは Mu を持ったまま動き、ブロックする処理
// （コマンド・ワーカー・入力待ち）の間だけ Mu を外す。並列 group の各分岐も Mu を取ってから進むため、
// 状態の変更と保存は常に 1 つずつ行われる。
package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/et8x8/melon/internal/clisessions"
	"github.com/et8x8/melon/internal/config"
	"github.com/et8x8/melon/internal/defs"
	"github.com/et8x8/melon/internal/expr"
	"github.com/et8x8/melon/internal/gitx"
	"github.com/et8x8/melon/internal/knowledge"
	"github.com/et8x8/melon/internal/launch"
	"github.com/et8x8/melon/internal/saferead"
	"github.com/et8x8/melon/internal/state"
	"github.com/et8x8/melon/internal/value"
)

// PauseSignal は人間の判断待ちで実行を一時停止することを表す。
type PauseSignal struct{ Msg string }

func (e *PauseSignal) Error() string { return e.Msg }

// ScopeFailure は当該ワークフロー／ステップファイルを強制的に失敗終了させる（上限超過など）。
type ScopeFailure struct{ Msg string }

func (e *ScopeFailure) Error() string { return e.Msg }

// FatalError は遷移や呼び出し元の分岐に関係なく、実行全体を直ちに失敗終了させる（安全上の理由で続行できない場合）。
type FatalError struct{ Msg string }

func (e *FatalError) Error() string { return e.Msg }

func fatalf(format string, a ...any) *FatalError { return &FatalError{Msg: fmt.Sprintf(format, a...)} }
func scopef(format string, a ...any) *ScopeFailure {
	return &ScopeFailure{Msg: fmt.Sprintf(format, a...)}
}

// handoverMaxBytes は引き継ぎメモの上限。
const handoverMaxBytes = 256 * 1024

// maxOutputBytes は出力ファイル（output.json）の上限。
const maxOutputBytes = 1024 * 1024

// Deps はエンジンの依存。
type Deps struct {
	// ControlDir は運用定義ディレクトリ（knowledge/ の書き込み先、${run.control_repo}）。
	ControlDir string
	// Repo は定義スナップショット。
	Repo     *defs.Repo
	Config   *config.Config
	Store    *state.Store
	Workers  WorkerExecutor
	Commands CommandRunner
	Log      func(string)
	// Prompt は端末で対話的に回答を求める（nil なら一時停止して後から回答する）。abort が閉じたら入力待ちを取り消す。
	Prompt func(message string, abort <-chan struct{}) (string, error)
	// YesandPath は実行中の yesand バイナリの絶対パス（${run.yesand}）。
	YesandPath string
	// AnswerPoll はワーカーの質問への回答を待つ間隔。
	AnswerPoll time.Duration
	// Environ はコマンド・ワーカーの起動に使う環境変数（既定は os.Environ）。
	Environ []string
}

type scope struct {
	flow        *defs.Flow
	prefix      string
	inputs      map[string]any
	maxSteps    int
	stepCount   int
	entryCounts map[string]int
	retryCounts map[string]int
	// bindings はこのファイルのセッション名 → ワークフローのセッション名。
	bindings map[string]string
	results  map[string]*state.StepResult
	nodes    map[string]*defs.Step
	// lastKeys はステップ ID → 直近の実行の記録のキー（選んだ遷移を、その記録に保存するため）。
	lastKeys map[string]string
}

// Outcome はワークフローの結果。
type Outcome struct {
	Status  string // success | failure
	Reason  string
	Outputs map[string]any
}

// Engine はワークフロー実行エンジン。
type Engine struct {
	d             Deps
	mu            *sync.Mutex
	sessionSpecs  map[string]defs.SessionSpec
	workflowModel string
	workflowEffrt string
	aborted       *FatalError
	abortCh       chan struct{}
	// hostMu は、サンドボックス外のコマンド（排他）と、worktree を変え得るワーカー・サンドボックス内のコマンド（共有）を分ける。
	// サンドボックス外のコマンドの前後で .git を確かめ、その変化を受け入れる間に、ほかの分岐が .git を書き換えられないようにする。
	// Mu を持ったまま取らない（Mu を外してから取る）。
	hostMu sync.RWMutex
	// interrupted は中断（SIGINT・SIGTERM）を受けたこと（Mu を持たずに読み書きする）。
	interrupted atomic.Bool
	// abortOnce は abortCh を一度だけ閉じる。
	abortOnce sync.Once
	// running は起動中のワーカーのターン（実行キー → worktree へ書き込めるか）。並列実行の実効権限の検査に使う。
	running map[string]bool
	// runtimeWrites はランタイム自身が worktree の中に書いたファイル（定義ディレクトリが worktree のとき、差分検査から除く）。
	runtimeWrites map[string]bool
}

// New はエンジンを作る。
func New(d Deps) *Engine {
	if d.AnswerPoll == 0 {
		d.AnswerPoll = 2 * time.Second
	}
	if d.Environ == nil {
		d.Environ = os.Environ()
	}
	if d.Log == nil {
		d.Log = func(string) {}
	}
	return &Engine{d: d, mu: &d.Store.Mu, abortCh: make(chan struct{}), running: map[string]bool{}, runtimeWrites: map[string]bool{}}
}

func (e *Engine) st() *state.RunState { return e.d.Store.State }
func (e *Engine) save()               { e.d.Store.Save() }

// unlocked は Mu を外して f を実行する（ブロックする処理に使う）。
func (e *Engine) unlocked(f func()) {
	e.mu.Unlock()
	defer e.mu.Lock()
	f()
}

// ResolveInputs は入力パラメータを定義に従って解決・型変換する（CLI からの入力は文字列で届く）。
func ResolveInputs(spec map[string]*defs.InputSpec, provided map[string]any, where string) (map[string]any, error) {
	for k := range provided {
		if _, ok := spec[k]; !ok {
			names := make([]string, 0, len(spec))
			for n := range spec {
				names = append(names, n)
			}
			sort.Strings(names)
			list := strings.Join(names, ", ")
			if list == "" {
				list = "なし"
			}
			return nil, fmt.Errorf("%s: 未定義の入力 %q が渡されました（定義済み: %s）", where, k, list)
		}
	}
	out := map[string]any{}
	names := make([]string, 0, len(spec))
	for n := range spec {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, name := range names {
		s := spec[name]
		if s == nil {
			s = &defs.InputSpec{}
		}
		v, ok := provided[name]
		if !ok || value.IsUndefined(v) {
			switch {
			case s.HasDefault:
				v = s.Default
			case s.Required:
				return nil, fmt.Errorf("%s: 必須の入力 %q が指定されていません", where, name)
			default:
				v = nil
			}
		}
		t := s.Type
		if t == "" {
			switch s.Default.(type) {
			case bool:
				t = "boolean"
			case float64:
				t = "number"
			}
		}
		if str, isStr := v.(string); isStr {
			switch t {
			case "boolean":
				switch strings.ToLower(strings.TrimSpace(str)) {
				case "true", "yes", "on", "1":
					v = true
				case "false", "no", "off", "0":
					v = false
				default:
					return nil, fmt.Errorf("%s: 入力 %q は真偽値です（値: %s）", where, name, str)
				}
			case "number":
				f, err := strconv.ParseFloat(strings.TrimSpace(str), 64)
				if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
					return nil, fmt.Errorf("%s: 入力 %q は数値です（値: %s）", where, name, str)
				}
				v = f
			}
		}
		out[name] = value.Normalize(v)
	}
	return out, nil
}

// RunWorkflow はワークフローを実行（または再開）する。Store.Mu を持たずに呼ぶ。
func (e *Engine) RunWorkflow(workflowID string, inputs map[string]any) (Outcome, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	f, err := e.d.Repo.Workflow(workflowID)
	if err != nil {
		return Outcome{}, err
	}
	e.sessionSpecs = f.SessionSpecs
	if e.sessionSpecs == nil {
		e.sessionSpecs = map[string]defs.SessionSpec{}
	}
	e.workflowModel = strings.TrimSpace(f.Model)
	e.workflowEffrt = strings.TrimSpace(f.Effort)
	if !e.d.Config.NonoEnabled() {
		e.d.Log("警告: config.yaml の nono.enabled が false のため、ワーカーとサンドボックス付き command を nono でラップしません（パス・通信の制限は効かず、コンテナ境界・PATH ラッパー・allowed_diff_paths・ワークフロー検証で運用します）")
	}
	bindings := map[string]string{}
	for n := range e.sessionSpecs {
		bindings[n] = n
	}
	sc := e.newScope(f, "", inputs, bindings)
	// 中断前に起動したワーカー・起動途中のターミナルが残っていれば、ほかの処理を始める前にすべて止める
	// （再開したワーカーは、CLI の会話の再開で起動し直す）
	if err := e.settleLeftovers(); err != nil {
		return Outcome{Status: "failure", Reason: err.Error(), Outputs: map[string]any{}}, nil
	}
	status, reason, err := func() (string, string, error) {
		// .git の改ざん検知の基準を、最初のステップより前に記録する（再開時は記録済みの基準を使う。
		// --continue-from では引き継ぎ元の最後の値と比べ、実行の間に変わっていないかを確かめる）
		if gitx.IsGitRepo(e.st().Worktree) {
			if e.st().GitIdentity == "" {
				id, err := e.readGitIdentity("実行の開始時")
				if err != nil {
					return "", "", err
				}
				e.st().GitIdentity = id
				e.save()
			} else if err := e.verifyGit("実行の開始時"); err != nil {
				return "", "", err
			}
		}
		return e.runScope(sc)
	}()
	if err != nil {
		var sf *ScopeFailure
		var fe *FatalError
		if errors.As(err, &sf) || errors.As(err, &fe) {
			return Outcome{Status: "failure", Reason: err.Error(), Outputs: map[string]any{}}, nil
		}
		return Outcome{}, err
	}
	return Outcome{Status: status, Reason: reason, Outputs: e.exportOutputs(sc)}, nil
}

func (e *Engine) newScope(f *defs.Flow, prefix string, inputs map[string]any, bindings map[string]string) *scope {
	nodes := map[string]*defs.Step{}
	defs.CollectSteps(f.Steps, nodes)
	ms := e.d.Config.Defaults.MaxSteps
	if f.MaxSteps != nil {
		ms = *f.MaxSteps
	}
	return &scope{flow: f, prefix: prefix, inputs: inputs, maxSteps: ms, entryCounts: map[string]int{}, retryCounts: map[string]int{}, bindings: bindings, results: map[string]*state.StepResult{}, nodes: nodes, lastKeys: map[string]string{}}
}

// sessionOf はこのファイルのセッション名を、ワークフローのセッション名へ解決する。
func (e *Engine) sessionOf(sc *scope, local string) (string, error) {
	g, ok := sc.bindings[local]
	if _, has := e.sessionSpecs[g]; !ok || !has {
		return "", scopef("%s: セッション %q がワークフローの sessions で提供されていません", sc.flow.Def.RelPath, local)
	}
	return g, nil
}

// sessionMetrics は when 式から参照できるセッションの状態（このファイルで使えるセッション名ごと）。
func (e *Engine) sessionMetrics(sc *scope) map[string]any {
	out := map[string]any{}
	for local, g := range sc.bindings {
		rec := e.st().Sessions[g]
		var idle any
		if rec != nil && rec.LastRunAt != "" {
			if t, err := time.Parse(time.RFC3339Nano, rec.LastRunAt); err == nil {
				idle = math.Floor(time.Since(t).Minutes())
			}
		}
		turns := 0.0
		if rec != nil {
			turns = float64(rec.Turns)
		}
		var existsCache *bool
		exists := func() bool {
			if existsCache == nil {
				v := rec != nil && e.conversationAvailable(rec)
				existsCache = &v
			}
			return *existsCache
		}
		out[local] = map[string]any{
			"idle_minutes": idle,
			"turns":        turns,
			// exists と使用率は会話の記録を読むので、式が参照したときだけ求める
			"exists": value.Lazy(func() any { return exists() }),
			// コンテキスト使用率は、CLI の会話の記録の最後の応答から求めた近似値（求められなければ null。null との比較は偽になる）
			"context_usage_percent": value.Lazy(func() any {
				if rec == nil || rec.ConversationCLI == "" || !exists() {
					return nil
				}
				a := e.d.Config.CLIs[rec.ConversationCLI]
				if a == nil {
					return nil
				}
				p, ok := clisessions.ContextUsagePercent(a, clisessions.IsolatedConfigDir(rec.LaunchDir, rec.ConversationCLI, a), rec.CLISessionID)
				if !ok {
					return nil
				}
				return p
			}),
		}
	}
	return out
}

// conversationAvailable はセッションに使える会話があるか（起動中のセッションがある、または再開と同じ基準で会話の記録を照合できる）。
func (e *Engine) conversationAvailable(rec *state.SessionRecord) bool {
	if rec.Live != nil && !rec.Live.Closed {
		return true
	}
	if rec.ConversationCLI == "" || rec.StartFresh {
		return false
	}
	a := e.d.Config.CLIs[rec.ConversationCLI]
	if a == nil || len(a.ResumeArgs) == 0 {
		return false
	}
	if !a.ResumeNeedsID() {
		return true
	}
	return rec.CLISessionID != "" && clisessions.SessionExists(a.SessionLog, clisessions.IsolatedConfigDir(rec.LaunchDir, rec.ConversationCLI, a), rec.CLISessionID)
}

// settleSessionID は、起動時に会話の ID を指定できない CLI で、起動前に控えた一覧から新しく増えた記録が 1 件のときだけ、その ID を記録する。
func (e *Engine) settleSessionID(g string, rec *state.SessionRecord, entry *state.JournalEntry, a *config.CLIAdapter, isoDir string) {
	if rec.CLISessionID != "" || a == nil || entry.KnownSessionIDs == nil {
		return
	}
	known := map[string]bool{}
	for _, id := range *entry.KnownSessionIDs {
		known[id] = true
	}
	now, ok := clisessions.ListSessionIDs(a.SessionLog, isoDir)
	var added []string
	for _, id := range now {
		if !known[id] {
			added = append(added, id)
		}
	}
	if ok && len(added) == 1 {
		rec.CLISessionID = added[0]
	} else {
		e.d.Log(fmt.Sprintf("  警告: セッション %q の会話の ID を一意に特定できませんでした（この会話は再開できません）", g))
	}
	entry.KnownSessionIDs = nil
	e.save()
}

func (e *Engine) ctx(sc *scope, extra map[string]any) map[string]any {
	steps := map[string]any{}
	for k, r := range sc.results {
		steps[k] = r.Ctx()
	}
	st := e.st()
	nullable := func(s string) any {
		if s == "" {
			return nil
		}
		return s
	}
	m := map[string]any{
		"inputs":   sc.inputs,
		"steps":    steps,
		"sessions": e.sessionMetrics(sc),
		"run": map[string]any{
			"id":           st.RunID,
			"worktree":     st.Worktree,
			"project":      nullable(st.Project),
			"base_commit":  nullable(st.BaseCommit),
			"control_repo": e.d.ControlDir,
			"state_dir":    e.d.Store.Dir,
			"yesand":       e.d.YesandPath,
		},
		"worktree": st.Worktree,
	}
	for k, v := range extra {
		m[k] = v
	}
	return m
}

func (e *Engine) exportOutputs(sc *scope) map[string]any {
	out := map[string]any{}
	for k, t := range sc.flow.Outputs {
		v, err := expr.Interpolate(t, e.ctx(sc, nil), nil)
		if err != nil {
			// 失敗終了などで参照先が未実行の場合は null にする
			out[k] = nil
			continue
		}
		out[k] = value.Plain(v)
	}
	return out
}

func stepIndex(steps []*defs.Step, id string) int {
	for i, s := range steps {
		if s.ID == id {
			return i
		}
	}
	return -1
}

// runScope はファイル内のトップレベルステップを状態遷移に従って実行する。
func (e *Engine) runScope(sc *scope) (string, string, error) {
	end, reason, _, _, err := e.runSequence(sc, sc.flow.Steps, false)
	if err != nil {
		return "", "", err
	}
	if end == seqFailure {
		return "failure", reason, nil
	}
	return "success", "", nil
}

// runSequence の終わり方。
const (
	seqEnd     = "end"     // 末尾のステップを終えた
	seqSuccess = "success" // finish: success
	seqFailure = "failure" // finish: failure（最上位では、遷移を指定していないステップの失敗も含む）
)

// runSequence は同じ階層のステップを状態遷移に従って実行する（遷移先は同じ階層だけ）。
// inGroup は順次の group の子として実行するか。遷移を指定していない子は、失敗しても次の子へ進む
// （最上位では、遷移を指定していないステップが失敗したら失敗終了する）。
// 戻り値は、終わり方・失敗の理由・実行した子それぞれの最後の結果。
func (e *Engine) runSequence(sc *scope, steps []*defs.Step, inGroup bool) (string, string, map[string]*state.StepResult, []string, error) {
	last := map[string]*state.StepResult{}
	var path []string
	if len(steps) == 0 {
		return seqEnd, "", last, path, nil
	}
	node := steps[0]
	for node != nil {
		result, err := e.execNode(sc, node)
		if err != nil {
			return "", "", nil, nil, err
		}
		last[node.ID] = result
		path = append(path, node.ID)
		action, err := e.decideTransition(sc, node, result, inGroup)
		if err != nil {
			return "", "", nil, nil, err
		}
		if action.Finish != "" {
			if action.Finish == "failure" {
				reason := fmt.Sprintf("ステップ %q の結果により失敗終了しました", node.ID)
				if result.Errors != "" {
					reason += ": " + result.Errors
				}
				return seqFailure, reason, last, path, nil
			}
			return seqSuccess, "", last, path, nil
		}
		if action.Next != "" {
			i := stepIndex(steps, action.Next)
			if i < 0 {
				return "", "", nil, nil, scopef("遷移先 %q が見つかりません", action.Next)
			}
			if err := e.bumpRetry(sc, action.Next); err != nil {
				return "", "", nil, nil, err
			}
			node = steps[i]
			continue
		}
		// 遷移指定がない場合: 成功なら次のステップへ。失敗なら、最上位ではこのファイルを失敗終了し、順次の group の中では次の子へ進む
		if result.Status == "failure" && !inGroup {
			reason := fmt.Sprintf("ステップ %q が失敗しました", node.ID)
			if result.Errors != "" {
				reason += ": " + result.Errors
			}
			return seqFailure, reason, last, path, nil
		}
		i := stepIndex(steps, node.ID)
		if i+1 < len(steps) {
			node = steps[i+1]
		} else {
			node = nil
		}
	}
	return seqEnd, "", last, path, nil
}

// decideTransition は、ステップの結果から遷移を選び、その実行の記録に保存する。中断前に選んであれば（再開時の再生）、
// 選び直さずに保存したものを使う（セッションの状態などが変わっていても、中断前に選んだ経路をたどる）。
func (e *Engine) decideTransition(sc *scope, node *defs.Step, r *state.StepResult, inGroup bool) (defs.Action, error) {
	entry := e.st().Journal[sc.lastKeys[node.ID]]
	if entry != nil && entry.Chosen != nil {
		return defs.Action{Next: entry.Chosen.Next, Finish: entry.Chosen.Finish}, nil
	}
	a, err := e.chooseTransition(sc, node, r, inGroup)
	if err != nil {
		return a, err
	}
	if entry != nil {
		entry.Chosen = &state.Transition{Next: a.Next, Finish: a.Finish}
		e.save()
	}
	return a, nil
}

// chooseTransition はステップの結果から遷移を選ぶ。遷移が決まらなければ空の Action を返す（呼び出し側の既定に従う）。
// inGroup は順次の group の子か（集約分岐を書いていない子 group が成功しなくても、失敗終了にはしない）。
func (e *Engine) chooseTransition(sc *scope, node *defs.Step, r *state.StepResult, inGroup bool) (defs.Action, error) {
	// 失敗したステップの戻り値は検証を通っていない可能性があるため、遷移条件からは参照させない
	outputs := map[string]any{}
	if r.Status != "failure" && r.Outputs != nil {
		outputs = r.Outputs
	}
	var exitCode any
	if r.ExitCode != nil {
		exitCode = float64(*r.ExitCode)
	}
	deref := func(p *string) string {
		if p == nil {
			return ""
		}
		return *p
	}
	tctx := e.ctx(sc, map[string]any{
		"outputs":   outputs,
		"status":    r.Status,
		"exit_code": exitCode,
		"stdout":    deref(r.Stdout),
		"stderr":    deref(r.Stderr),
		"errors":    r.Errors,
	})
	if node.Type == "group" && r.Aggregate != "" {
		var a *defs.Action
		switch r.Aggregate {
		case "all_succeeded":
			a = node.OnAllSucceeded
		case "some_succeeded":
			a = node.OnSomeSucceeded
		default:
			a = node.OnAllFailed
		}
		if a != nil {
			return *a, nil
		}
		// 既定: 全て成功なら次へ、それ以外は失敗終了。順次の group の子なら、transitions・on_failure を評価し、
		// それもなければ失敗しても次の子へ進む（下の遷移と呼び出し側の既定に任せる）
		if r.Aggregate != "all_succeeded" && !inGroup {
			return defs.Action{Finish: "failure"}, nil
		}
	}
	for _, t := range node.Transitions {
		if t.IsDefault {
			return t.Action, nil
		}
		v, err := expr.Evaluate(t.When, tctx, false)
		if err != nil {
			return defs.Action{}, scopef("ステップ %q の遷移条件 %q を評価できません: %v", node.ID, t.When, err)
		}
		if expr.Truthy(v) {
			return t.Action, nil
		}
	}
	if r.Status != "failure" {
		if node.OnSuccess != nil {
			return *node.OnSuccess, nil
		}
	} else if node.OnFailure != nil {
		return *node.OnFailure, nil
	}
	return defs.Action{}, nil
}

// countSessionRun は、この実行の中でのセッションの実行回数を数え、2 回目以降は差し戻し回数に加算する（count_as_retry: false なら加算しない）。
func (e *Engine) countSessionRun(g string, node *defs.Step, entry *state.JournalEntry) error {
	st := e.st()
	if st.SessionCounts == nil {
		st.SessionCounts = map[string]*state.SessionCount{}
	}
	cur := st.SessionCounts[g]
	if cur == nil {
		cur = &state.SessionCount{}
		st.SessionCounts[g] = cur
	}
	if !entry.Counted {
		cur.Runs++
		if cur.Runs > 1 && (node.CountAsRetry == nil || *node.CountAsRetry) {
			cur.Retries++
		}
		entry.Counted = true
		e.save()
	}
	if spec := e.sessionSpecs[g]; spec.MaxRetries != nil && cur.Retries > *spec.MaxRetries {
		return scopef("セッション %q の差し戻し上限（max_retries: %d）を超えました", g, *spec.MaxRetries)
	}
	return nil
}

// bumpRetry は、同じファイルの再利用ステップ（type: step）への差し戻しを数える（上限は type: step の max_retries）。
func (e *Engine) bumpRetry(sc *scope, targetID string) error {
	target := sc.nodes[targetID]
	if target == nil || target.Type != "step" || sc.entryCounts[targetID] == 0 {
		return nil
	}
	c := sc.retryCounts[targetID] + 1
	sc.retryCounts[targetID] = c
	if target.MaxRetries != nil && c > *target.MaxRetries {
		return scopef("ステップ %q の差し戻し上限（max_retries: %d）を超えました", targetID, *target.MaxRetries)
	}
	return nil
}

func (e *Engine) removeActive(key string) {
	var rest []string
	for _, k := range e.st().Active {
		if k != key {
			rest = append(rest, k)
		}
	}
	if rest == nil {
		rest = []string{}
	}
	e.st().Active = rest
}

func (e *Engine) execNode(sc *scope, node *defs.Step) (*state.StepResult, error) {
	sc.stepCount++
	if sc.stepCount > sc.maxSteps {
		return nil, scopef("%s の上限ステップ数（max_steps: %d）を超えました", sc.flow.Def.RelPath, sc.maxSteps)
	}
	sc.entryCounts[node.ID]++
	key := fmt.Sprintf("%s%s#%d", sc.prefix, node.ID, sc.entryCounts[node.ID])
	sc.lastKeys[node.ID] = key

	journal := e.st().Journal
	done := journal[key]
	if done != nil && done.Status == "done" && done.Result != nil {
		// 中断前に完了済み: 結果を再生する（セッションの状態は state.sessions に記録済み）。group は、実際に実行した子の
		// 記録をたどって、子の実行回数・結果・消費したステップ数を中断前と同じにする（条件や遷移は決め直さない）
		if node.Type == "group" {
			if err := e.replayGroup(sc, node, done.Result); err != nil {
				return nil, err
			}
		}
		sc.results[node.ID] = done.Result
		return done.Result, nil
	}
	// 実行全体の中止（ほかの分岐の致命的なエラー、停止を確かめられないワーカー）があれば、次の処理を始めない
	if err := e.abortReason(); err != nil {
		return nil, err
	}
	if done != nil && done.Status == "started" && node.Type == "command" {
		// 中断前に開始していたコマンドは、完了したか分からないため再実行する（コマンドは冪等に書く前提）
		e.d.Log(fmt.Sprintf("  警告: 中断前に開始済みだったコマンド %s を再実行します", key))
	}
	entry := done
	if entry == nil {
		entry = &state.JournalEntry{Key: key, StepID: node.ID, Type: node.Type, Status: "started", StartedAt: state.Now()}
	}
	journal[key] = entry
	e.removeActive(key)
	e.st().Active = append(e.st().Active, key)
	e.save()

	result, err := e.execByType(sc, node, key, entry)
	if err != nil {
		e.noteFatal(err)
		var fe *FatalError
		var ps *PauseSignal
		var sf *ScopeFailure
		if errors.As(err, &ps) || errors.As(err, &sf) || errors.As(err, &fe) {
			e.removeActive(key)
			e.save()
			return nil, err
		}
		result = &state.StepResult{Status: "failure", Errors: "ランタイムエラー: " + err.Error()}
	}
	entry = journal[key]
	entry.Status = "done"
	entry.FinishedAt = state.Now()
	entry.Result = result
	e.removeActive(key)
	sc.results[node.ID] = result
	e.save()
	// ワーカーのターミナルは、ステップの結果を保存してから閉じる
	if err := e.closeTurn(key, entry); err != nil {
		e.noteFatal(err)
		return nil, err
	}
	e.d.Store.Event("step_done", map[string]any{"key": key, "type": node.Type, "status": result.Status})
	label := map[string]string{"failure": "失敗", "skipped": "スキップ"}[result.Status]
	if label == "" {
		label = "成功"
	}
	msg := fmt.Sprintf("[%s] %s", label, key)
	if result.Status == "failure" && result.Errors != "" {
		msg += ": " + strings.SplitN(result.Errors, "\n", 2)[0]
	}
	e.d.Log(msg)
	return result, nil
}

// settleLeftovers は、中断前に起動して止まったことを確かめていないワーカーと、起動途中のターミナルを止める。
// 止めたことを確かめられなければ、停止未確認を記録して実行全体を中止する（同じ worktree でワーカーを 2 つ動かさない）。
func (e *Engine) settleLeftovers() error {
	st := e.st()
	var list []*state.WorkerSession
	for _, j := range st.Journal {
		list = append(list, j.Session)
		if j.Result != nil {
			list = append(list, j.Result.Session)
		}
	}
	for _, r := range st.Sessions {
		list = append(list, r.Live)
	}
	type target struct {
		id string
		s  state.WorkerSession
	}
	// 中断されたワーカーのターン（起動したが、完了報告も権限追加の要求も記録していないもの。中断時に止めたものを含む）
	var interrupted []string
	for k, j := range st.Journal {
		if j.Status == "started" && j.Session != nil && j.Reported == nil && j.PendingEscalation == 0 {
			interrupted = append(interrupted, k)
		}
	}
	seen := map[string]bool{}
	var targets []target
	for _, s := range list {
		if s == nil || s.Closed {
			continue
		}
		id := s.TerminalHandle + "\x00" + s.DispatchID + "\x00" + s.FakeSessionID
		if !seen[id] {
			seen[id] = true
			targets = append(targets, target{id, *s})
		}
	}
	if len(targets) == 0 && len(st.LaunchingTerminals) == 0 && len(interrupted) == 0 {
		return nil
	}
	stopped := map[string]bool{}
	cleaned := true
	e.unlocked(func() {
		for _, t := range targets {
			s := t.s
			stopped[t.id] = e.d.Workers.Release(&s)
		}
		cleaned = e.d.Workers.Cleanup()
	})
	ok := cleaned
	for _, s := range list {
		if s == nil || s.Closed {
			continue
		}
		if stopped[s.TerminalHandle+"\x00"+s.DispatchID+"\x00"+s.FakeSessionID] {
			s.Closed = true
		} else {
			ok = false
		}
	}
	if !ok {
		st.StopUnconfirmed = true
		e.save()
		return fatalf("中断前に起動したワーカーを停止できたことを確認できないため、実行を中止しました。Orca でターミナルを確認してください")
	}
	// 停止の記録と引き継ぎの情報を、1 回の保存で書く（間で中断しても、停止だけが記録された状態にしない）。
	// 回答の受け付け（yesand run --answer）とは、実行ごとの回答のロックで排他にする
	unlock, err := state.LockAnswers(e.d.Store.Dir)
	if err != nil {
		return fatalf("回答のロックを取れません: %v", err)
	}
	defer unlock()
	for _, k := range interrupted {
		e.carryOverInterrupted(k)
	}
	e.save()
	e.d.Log("  中断前に起動したワーカーを止めました（会話は再開して続けます）")
	return nil
}

// carryOverInterrupted は、止めたワーカーのターンの情報を次の起動へ引き継ぐ。
//   - 回答を受け付けて、まだ届けていなかった質問は、質問と回答を次のプロンプトで渡す。回答のない質問は判断待ちから取り下げる
//   - 起動時に会話の ID を指定できない CLI では、止めた後の会話の記録と起動前の一覧を照合して、会話の ID を確定する
func (e *Engine) carryOverInterrupted(key string) {
	st := e.st()
	j := st.Journal[key]
	// 何度中断しても同じ結果になるようにする（引き継ぎ済みの回答は残し、新しく受け付けた回答だけを足す）
	j.Interrupted = true
	// このターンで受け付けた回答は、ワーカーへ届いたかに関係なく引き継ぐ（届けた後なら、同じ回答をもう一度伝えるだけ）
	j.CarriedAnswers = append(j.CarriedAnswers, j.Answers...)
	j.Answers = nil
	prefix := key + ":question-"
	var rest []*state.Pending
	for _, p := range st.Pending {
		if p.Kind != "question" || !strings.HasPrefix(p.Key, prefix) {
			rest = append(rest, p)
			continue
		}
		f := AnswerFile(e.d.Store.Dir, p.Key)
		if a, err := saferead.ReadFile(filepath.Dir(f), filepath.Base(f), 1024*1024, ""); err == nil {
			j.CarriedAnswers = append(j.CarriedAnswers, state.QuestionAnswer{Question: p.Message, Answer: a})
		} else {
			j.DroppedQuestions = append(j.DroppedQuestions, p.Key)
		}
	}
	if rest == nil {
		rest = []*state.Pending{}
	}
	st.Pending = rest
	if j.Session == nil {
		return
	}
	g := j.Session.SessionName
	rec := st.Sessions[g]
	if rec == nil || rec.ConversationCLI == "" {
		return
	}
	a := e.d.Config.CLIs[rec.ConversationCLI]
	e.settleSessionID(g, rec, j, a, clisessions.IsolatedConfigDir(rec.LaunchDir, rec.ConversationCLI, a))
}

// errInterrupted は中断による実行全体の中止。
var errInterrupted = &FatalError{Msg: "中断しました"}

// Interrupt は中断（SIGINT・SIGTERM）を実行全体の中止として伝える。状態のロック（Mu）を待たずに、
// 入力待ち・受信待ち・実行中のコマンドを止め、新しいステップを始めないようにする。
func (e *Engine) Interrupt() {
	e.interrupted.Store(true)
	e.closeAbort()
}

// Interrupted は中断を受けたかを返す。
func (e *Engine) Interrupted() bool { return e.interrupted.Load() }

func (e *Engine) closeAbort() { e.abortOnce.Do(func() { close(e.abortCh) }) }

// noteFatal は、実行全体を中止するエラーを、並列のほかの分岐（入力待ち・受信待ち・実行中のコマンド）にも伝える。
func (e *Engine) noteFatal(err error) {
	var fe *FatalError
	if errors.As(err, &fe) && e.aborted == nil {
		e.aborted = fe
		e.closeAbort()
	}
}

// holdShared は hostMu を共有で取る（ワーカーが動き得る間。Mu を外して取る）。
func (e *Engine) holdShared(held *bool) {
	if !*held {
		e.unlocked(func() { e.hostMu.RLock() })
		*held = true
	}
}

// dropShared は holdShared で取った hostMu を外す（ワーカーの停止を確かめた後に呼ぶ）。
func (e *Engine) dropShared(held *bool) {
	if *held {
		e.hostMu.RUnlock()
		*held = false
	}
}

// releaseShared は hostMu を共有で持ってワーカーを止める（止めるまでサンドボックス外のコマンドを動かさない）。
func (e *Engine) releaseShared(s *state.WorkerSession) bool {
	held := false
	e.holdShared(&held)
	defer e.dropShared(&held)
	return e.release(s)
}

// closeTurn は終わったステップのワーカーのターミナルを閉じる。止まったことを確かめられなければ、停止未確認を記録して実行を中止する。
func (e *Engine) closeTurn(key string, entry *state.JournalEntry) error {
	s := entry.Session
	if s == nil || s.Closed {
		return nil
	}
	if !e.releaseShared(s) {
		e.st().StopUnconfirmed = true
		e.save()
		return fatalf("%s のワーカーを停止できたことを確認できません。Orca でターミナルを閉じてください", key)
	}
	s.Closed = true
	if entry.Result != nil && entry.Result.Session != nil {
		entry.Result.Session.Closed = true
	}
	if s.SessionName != "" {
		if rec := e.st().Sessions[s.SessionName]; rec != nil && rec.Live != nil && rec.Live.TerminalHandle == s.TerminalHandle && rec.Live.DispatchID == s.DispatchID {
			rec.Live.Closed = true
		}
	}
	e.save()
	return nil
}

// release はワーカーを止める（Mu を外して呼ぶ）。
func (e *Engine) release(s *state.WorkerSession) bool {
	if s == nil {
		return true
	}
	var ok bool
	cp := *s
	e.unlocked(func() { ok = e.d.Workers.Release(&cp) })
	if ok {
		s.Closed = true
	}
	return ok
}

// abortReason は実行全体を中止するエラー（どれかの分岐で起きた最初のもの、または停止未確認）を返す。
func (e *Engine) abortReason() error {
	if e.aborted != nil {
		return e.aborted
	}
	if e.interrupted.Load() {
		return errInterrupted
	}
	if e.st().StopUnconfirmed {
		return fatalf("停止を確認できないワーカーがあるため、実行を中止しました。Orca でターミナルを確認してください")
	}
	return nil
}

func (e *Engine) execByType(sc *scope, node *defs.Step, key string, entry *state.JournalEntry) (*state.StepResult, error) {
	if node.When != nil {
		var v any
		var err error
		switch w := node.When.(type) {
		case bool:
			v = w
		case string:
			if strings.Contains(w, "${") {
				v, err = expr.Interpolate(w, e.ctx(sc, nil), nil)
			} else {
				v, err = expr.Evaluate(w, e.ctx(sc, nil), false)
			}
		default:
			v = w
		}
		if err != nil {
			return &state.StepResult{Status: "failure", Errors: "実行条件（when）を評価できません: " + err.Error()}, nil
		}
		if !expr.Truthy(v) {
			return &state.StepResult{Status: "skipped"}, nil
		}
	}
	e.d.Log(fmt.Sprintf("[開始] %s (%s)", key, node.Type))
	e.d.Store.Event("step_start", map[string]any{"key": key, "type": node.Type})
	switch node.Type {
	case "command":
		return e.execCommand(sc, node, key)
	case "step":
		return e.execStepCall(sc, node, key)
	case "group":
		return e.execGroup(sc, node)
	case "human_approval":
		return e.execApproval(sc, node, key)
	case "worker":
		return e.execWorker(sc, node, key, entry)
	case "session":
		return e.execSessionControl(sc, node, key, entry)
	}
	return nil, scopef("未知のステップ種別 %q です", node.Type)
}

// ---------------------------------------------------------------------------
// command
// ---------------------------------------------------------------------------

func (e *Engine) execCommand(sc *scope, node *defs.Step, key string) (*state.StepResult, error) {
	c := e.ctx(sc, nil)
	// 埋め込み値はシェルクォートして、値に含まれる記号がコマンドとして解釈されないようにする
	cmd, err := expr.InterpolateString(node.Cmd, c, expr.ShellQuote)
	if err != nil {
		return &state.StepResult{Status: "failure", Errors: "コマンドの展開に失敗しました: " + err.Error()}, nil
	}
	env := map[string]string{}
	for k, v := range node.Env {
		s, err := expr.InterpolateString(value.Stringify(v), c, nil)
		if err != nil {
			return &state.StepResult{Status: "failure", Errors: "コマンドの展開に失敗しました: " + err.Error()}, nil
		}
		env[k] = s
	}
	cwd := e.st().Worktree
	if node.Cwd != "" {
		s, err := expr.InterpolateString(node.Cwd, c, nil)
		if err != nil {
			return &state.StepResult{Status: "failure", Errors: "コマンドの展開に失敗しました: " + err.Error()}, nil
		}
		if filepath.IsAbs(s) {
			cwd = filepath.Clean(s)
		} else {
			cwd = filepath.Join(e.st().Worktree, s)
		}
	}
	secs := e.d.Config.Defaults.CommandTimeoutSeconds
	if node.TimeoutSeconds != nil {
		secs = int(math.Ceil(*node.TimeoutSeconds))
	}
	timeout := time.Duration(secs) * time.Second
	dir := e.d.Store.StepDir(key)
	sandboxed := node.Sandbox != nil && node.Sandbox.Enabled
	// サンドボックス外のコマンドでは、Git のフックと fsmonitor を起動しない。ステップの env で上書きできる
	reqEnv := map[string]string{}
	for k, v := range gitx.TrustedGitEnv {
		reqEnv[k] = v
	}
	for k, v := range env {
		reqEnv[k] = v
	}
	req := CommandRequest{Cmd: cmd, Cwd: cwd, Env: reqEnv, Timeout: timeout}
	if sandboxed {
		// ワーカーが書いたコード（テストなど）を実行し得るため、サンドボックス内で秘密情報を含まない環境変数だけで動かす
		var warnings []string
		sb, err := launch.BuildCommandSandbox(e.d.Config, node.Sandbox.Spec, e.st().Worktree, cwd, filepath.Join(dir, "sandbox"), &warnings, env, e.d.Store.Dir, state.StateDir(e.d.Store.Root), e.d.Environ)
		for _, w := range warnings {
			e.d.Log("  警告: " + w)
		}
		if err != nil {
			return &state.StepResult{Status: "failure", Errors: "サンドボックスを用意できません: " + err.Error()}, nil
		}
		full := launch.MinimalEnv(e.d.Environ)
		for k, v := range sb.Env {
			full[k] = v
		}
		for k, v := range env {
			full[k] = v
		}
		req = CommandRequest{Cmd: cmd, Argv: append(append([]string(nil), sb.Prefix...), "/bin/sh", "-c", cmd), Cwd: cwd, Env: full, ReplaceEnv: true, Timeout: timeout}
	}
	req.Abort = e.abortCh
	// サンドボックス外のコマンドは、ワーカー・サンドボックス内のコマンドが動いていない間に、
	// .git の改ざんがないことを確かめてから実行する（実行後の .git の変化を受け入れるため）
	if sandboxed {
		e.unlocked(func() { e.hostMu.RLock() })
		defer e.hostMu.RUnlock()
	} else {
		e.unlocked(func() { e.hostMu.Lock() })
		defer e.hostMu.Unlock()
	}
	// 排他の解除を待つ間に中止が決まっていれば、コマンドを起動しない
	if err := e.abortReason(); err != nil {
		return nil, err
	}
	git := gitx.IsGitRepo(e.st().Worktree) || e.st().GitIdentity != ""
	if git && !sandboxed {
		if err := e.verifyGit(fmt.Sprintf("コマンド %q（%s）の実行前", node.ID, key)); err != nil {
			return nil, err
		}
	}
	var out CommandOutcome
	e.unlocked(func() { out = e.d.Commands.Run(req) })
	if out.Lingering {
		// 残ったプロセスが worktree や .git を書き換え得るので、ほかのコマンドやワーカーを動かさずに中止する
		e.st().StopUnconfirmed = true
		e.save()
		return nil, fatalf("コマンド %q（%s）の終了後も、そのプロセスグループのプロセスを停止できたことを確認できません。プロセスを確認してください", node.ID, key)
	}
	if err := e.abortReason(); err != nil {
		return nil, err
	}
	if git {
		// サンドボックス内のコマンドは .git を変えていないことを確かめ、サンドボックス外の信頼したコマンドによる変化は受け入れる
		if sandboxed {
			if err := e.verifyGit(fmt.Sprintf("コマンド %q（%s）の実行中", node.ID, key)); err != nil {
				return nil, err
			}
		} else if err := e.refreshGit(); err != nil {
			return nil, err
		}
	}
	_ = os.WriteFile(filepath.Join(dir, "command.txt"), []byte(cmd+"\n"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "stdout.log"), []byte(out.Stdout), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "stderr.log"), []byte(out.Stderr), 0o600)
	// 末尾の改行 1 つは除く（`${steps.x.stdout}` を値として使いやすくするため）
	stdout := strings.TrimSuffix(strings.TrimSuffix(out.Stdout, "\n"), "\r")
	r := &state.StepResult{Status: "success", ExitCode: state.Int(out.ExitCode), Stdout: state.Str(stdout), Stderr: state.Str(out.Stderr)}
	if out.ExitCode != 0 {
		r.Status = "failure"
		var parts []string
		for _, s := range []string{"$ " + cmd, fmt.Sprintf("終了コード: %d", out.ExitCode), Tail(strings.TrimSpace(out.Stderr), 4000), Tail(strings.TrimSpace(out.Stdout), 4000)} {
			if s != "" {
				parts = append(parts, s)
			}
		}
		r.Errors = strings.Join(parts, "\n")
	}
	return r, nil
}

// ---------------------------------------------------------------------------
// step（再利用ステップ呼び出し）
// ---------------------------------------------------------------------------

func (e *Engine) execStepCall(sc *scope, node *defs.Step, key string) (*state.StepResult, error) {
	id, err := defs.StepIDFromUses(node.Uses)
	if err != nil {
		return &state.StepResult{Status: "failure", Errors: err.Error()}, nil
	}
	f, err := e.d.Repo.Step(id)
	if err != nil {
		return &state.StepResult{Status: "failure", Errors: err.Error()}, nil
	}
	with := map[string]any{}
	if node.With != nil {
		v, err := expr.InterpolateDeep(node.With, e.ctx(sc, nil))
		if err != nil {
			return &state.StepResult{Status: "failure", Errors: err.Error()}, nil
		}
		with, _ = value.Plain(v).(map[string]any)
	}
	inputs, err := ResolveInputs(f.Inputs, with, f.Def.RelPath)
	if err != nil {
		return &state.StepResult{Status: "failure", Errors: err.Error()}, nil
	}
	// 呼び出し先が要求するセッションを、呼び出し側の割り当て（省略時は同名）でワークフローのセッションへ結びつける
	bindings := map[string]string{}
	for _, name := range f.RequiredSessions {
		local := name
		if v, ok := node.Sessions[name]; ok {
			local = v
		}
		g, ok := sc.bindings[local]
		if !ok {
			return &state.StepResult{Status: "failure", Errors: fmt.Sprintf("%s が要求するセッション %q を %s が提供していません", f.Def.RelPath, name, sc.flow.Def.RelPath)}, nil
		}
		bindings[name] = g
	}
	child := e.newScope(f, key+"/", inputs, bindings)
	status, reason, err := e.runScope(child)
	if err != nil {
		var sf *ScopeFailure
		if !errors.As(err, &sf) {
			return nil, err
		}
		status, reason = "failure", sf.Msg
	}
	r := &state.StepResult{Status: status, Outputs: e.exportOutputs(child)}
	if reason != "" {
		r.Errors = f.Def.RelPath + ": " + reason
	}
	return r, nil
}

// ---------------------------------------------------------------------------
// group（入れ子ステップ）
// ---------------------------------------------------------------------------

func (e *Engine) execGroup(sc *scope, node *defs.Step) (*state.StepResult, error) {
	results := map[string]*state.StepResult{}
	if node.Execution == "parallel" {
		type res struct {
			r   *state.StepResult
			err error
		}
		out := make([]res, len(node.Steps))
		var wg sync.WaitGroup
		e.unlocked(func() {
			for i, c := range node.Steps {
				wg.Add(1)
				go func(i int, c *defs.Step) {
					defer wg.Done()
					e.mu.Lock()
					defer e.mu.Unlock()
					r, err := e.execNode(sc, c)
					out[i] = res{r, err}
				}(i, c)
			}
			wg.Wait()
		})
		// 致命的なエラー → 上限超過など → 一時停止 の順で優先する
		for _, pick := range []func(error) bool{
			func(err error) bool { var x *FatalError; return errors.As(err, &x) },
			func(err error) bool { var x *ScopeFailure; return errors.As(err, &x) },
			func(err error) bool { var x *PauseSignal; return errors.As(err, &x) },
			func(err error) bool { return err != nil },
		} {
			for _, o := range out {
				if pick(o.err) {
					return nil, o.err
				}
			}
		}
		for i, c := range node.Steps {
			results[c.ID] = out[i].r
		}
		path := make([]string, len(node.Steps))
		for i, c := range node.Steps {
			path[i] = c.ID
		}
		return aggregateGroup(node.Steps, results, path, seqEnd, ""), nil
	}
	// 順次: 子の遷移（同じ階層・finish はこの group の終了）に従って実行する
	end, reason, last, path, err := e.runSequence(sc, node.Steps, true)
	if err != nil {
		return nil, err
	}
	return aggregateGroup(node.Steps, last, path, end, reason), nil
}

// replayGroup は完了済みの group の子を、記録した実行順（Path）でたどり、子の実行回数・結果・消費したステップ数・
// 再利用ステップへの差し戻し回数を復元する（条件や遷移は評価しない。子の記録がなければ中止する）。
// 子を実行しなかった group（when によるスキップなど）は Path がないので、何も再生しない。
func (e *Engine) replayGroup(sc *scope, node *defs.Step, r *state.StepResult) error {
	var prev *state.Transition
	for _, id := range r.Path {
		i := stepIndex(node.Steps, id)
		if i < 0 {
			return fatalf("group %q の記録にある子 %q が定義にありません（定義スナップショットと記録が一致しません）", node.ID, id)
		}
		child := node.Steps[i]
		sc.stepCount++
		// 実行時と同じく、明示した next で再利用ステップに再び入ったときだけ差し戻しを数える（bumpRetry と同じ条件）
		if prev != nil && prev.Next == id && child.Type == "step" && sc.entryCounts[id] > 0 {
			sc.retryCounts[id]++
		}
		sc.entryCounts[id]++
		key := fmt.Sprintf("%s%s#%d", sc.prefix, id, sc.entryCounts[id])
		sc.lastKeys[id] = key
		j := e.st().Journal[key]
		if j == nil || j.Status != "done" || j.Result == nil {
			return fatalf("group %q の子 %s の記録がありません（再開できません）", node.ID, key)
		}
		prev = j.Chosen
		sc.results[id] = j.Result
		if child.Type == "group" {
			if err := e.replayGroup(sc, child, j.Result); err != nil {
				return err
			}
		}
	}
	return nil
}

// aggregateGroup は group の子の結果を集約する。末尾まで実行して終わったときは、実行した子それぞれの最後の結果で集約する
// （実行していない子は数えない）。子の finish: success で終わったら all_succeeded、finish: failure なら all_failed。
func aggregateGroup(children []*defs.Step, results map[string]*state.StepResult, path []string, end, reason string) *state.StepResult {
	ok, ran := 0, 0
	var errs []string
	for _, c := range children {
		r := results[c.ID]
		if r == nil {
			continue
		}
		ran++
		if r.Status != "failure" {
			ok++
			continue
		}
		msg := r.Errors
		if msg == "" {
			msg = "（詳細なし）"
		}
		errs = append(errs, "### "+c.ID+"\n"+msg)
	}
	agg := "some_succeeded"
	switch {
	case end == seqSuccess:
		agg = "all_succeeded"
	case end == seqFailure:
		agg = "all_failed"
		if len(errs) == 0 {
			errs = append(errs, reason)
		}
	case ok == ran:
		agg = "all_succeeded"
	case ok == 0:
		agg = "all_failed"
	}
	r := &state.StepResult{Status: "failure", Children: results, Aggregate: agg, Errors: strings.Join(errs, "\n\n"), Path: path}
	if agg == "all_succeeded" {
		r.Status, r.Errors = "success", ""
	}
	return r
}

// ---------------------------------------------------------------------------
// human_approval
// ---------------------------------------------------------------------------

func decisionResult(decision, comment string) *state.StepResult {
	var c any
	if comment != "" {
		c = comment
	}
	if decision == "approved" {
		return &state.StepResult{Status: "success", Outputs: map[string]any{"approved": true, "comment": c}}
	}
	msg := "承認されませんでした"
	if comment != "" {
		msg += ": " + comment
	}
	return &state.StepResult{Status: "failure", Outputs: map[string]any{"approved": false, "comment": c}, Errors: msg}
}

func (e *Engine) execApproval(sc *scope, node *defs.Step, key string) (*state.StepResult, error) {
	message, err := expr.InterpolateString(node.Message, e.ctx(sc, nil), nil)
	if err != nil {
		// 展開できない場合は原文のまま提示する
		message = node.Message
	}
	if d := e.st().Decisions[key]; d != nil {
		return decisionResult(d.Decision, d.Comment), nil
	}
	if e.d.Prompt != nil {
		if err := e.abortReason(); err != nil {
			return nil, err
		}
		var input string
		var perr error
		e.unlocked(func() { input, perr = e.d.Prompt(message+"\n承認しますか？ [y/N] ", e.abortCh) })
		if err := e.abortReason(); err != nil {
			return nil, err
		}
		if perr != nil {
			return nil, perr
		}
		decision := "rejected"
		if a := strings.ToLower(strings.TrimSpace(input)); a == "y" || a == "yes" {
			decision = "approved"
		}
		e.st().Decisions[key] = &state.Decision{Decision: decision, DecidedAt: state.Now()}
		e.save()
		return decisionResult(decision, ""), nil
	}
	e.d.Store.AddPending(state.Pending{Key: key, Kind: "approval", Message: message})
	return nil, &PauseSignal{Msg: "人間の承認待ち: " + key}
}

// ---------------------------------------------------------------------------
// worker（名前付きセッションの 1 ターン）
// ---------------------------------------------------------------------------

func (e *Engine) execWorker(sc *scope, node *defs.Step, key string, entry *state.JournalEntry) (*state.StepResult, error) {
	g, err := e.sessionOf(sc, node.Session)
	if err != nil {
		return nil, err
	}
	if err := e.countSessionRun(g, node, entry); err != nil {
		return nil, err
	}
	task, err := expr.InterpolateString(node.Prompt, e.ctx(sc, nil), nil)
	if err != nil {
		return &state.StepResult{Status: "failure", Errors: "プロンプトの展開に失敗しました: " + err.Error()}, nil
	}
	var timeout time.Duration
	if node.TimeoutMinutes != nil {
		timeout = time.Duration(*node.TimeoutMinutes * float64(time.Minute))
	}
	t, err := e.runSessionTurn(g, key, entry, func(string, string) string { return task }, timeout, true)
	if err != nil {
		return nil, err
	}
	return t.result, nil
}

// sessionRecord はセッションの記録を取り出す（なければ作る）。引き継いだ記録のワーカーが違えば、新しい記録にする。
func (e *Engine) sessionRecord(g, workerID string) *state.SessionRecord {
	st := e.st()
	if st.Sessions == nil {
		st.Sessions = map[string]*state.SessionRecord{}
	}
	cur := st.Sessions[g]
	if cur != nil && cur.WorkerID == workerID {
		return cur
	}
	if cur != nil {
		e.d.Log(fmt.Sprintf("  警告: セッション %q のワーカーが %s から %s に変わったため、新しいセッションとして始めます", g, cur.WorkerID, workerID))
	}
	// 起動用ディレクトリはワーカーが書き込める部分（CLI の隔離設定）を含むので、ワーカーが変わったら別のディレクトリにする
	rec := &state.SessionRecord{Name: g, WorkerID: workerID, LaunchDir: e.newLaunchDir(g)}
	st.Sessions[g] = rec
	e.save()
	return rec
}

func (e *Engine) newLaunchDir(g string) string {
	return filepath.Join(e.d.Store.Dir, "sessions", g, "launch-"+state.RandomHex(4))
}

type turnResult struct {
	result    *state.StepResult
	outputDir string
	prefix    string
	outReal   string
}

func failTurn(msg string) *turnResult {
	return &turnResult{result: &state.StepResult{Status: "failure", Errors: msg}}
}

func (e *Engine) removeOutputs(outputDir string, names launch.OutputFileNames, prefix string) {
	for _, n := range []string{names.Output, names.Learnings, prefix + "handover.md"} {
		saferead.RemoveEntry(filepath.Join(outputDir, n))
	}
}

func (e *Engine) readBaseline(file string) (gitx.Baseline, error) {
	var b gitx.Baseline
	data, err := os.ReadFile(file)
	if err != nil {
		return b, err
	}
	err = json.Unmarshal(data, &b)
	return b, err
}

// runSessionTurn は名前付きセッションで 1 ターンを実行する。
//   - 中断前に起動済みのワーカーがあれば、その完了待ちへ再接続する
//   - なければ新しいターミナルで起動する（以前の会話があれば CLI の再開機能で開き、新しい会話なら引き継ぎメモや経緯の要約を先頭に添える）
//   - エージェントが利用できなければ、同じ worktree のまま未試行の候補へ切り替える
func (e *Engine) runSessionTurn(g, key string, entry *state.JournalEntry, prompt func(outputDir, prefix string) string, timeout time.Duration, readOutputs bool) (*turnResult, error) {
	spec := e.sessionSpecs[g]
	workerID := spec.Worker
	worker, err := e.d.Repo.Worker(workerID)
	if err != nil {
		return failTurn("ワーカー定義を読めません: " + err.Error()), nil
	}
	candidates, err := defs.ResolveCandidates(e.d.Repo, worker)
	if err != nil {
		return failTurn("エージェント候補を解決できません: " + err.Error()), nil
	}
	// sessions.<名前> > workflow > エージェント候補の既定
	model := strings.TrimSpace(spec.Model)
	if model == "" {
		model = e.workflowModel
	}
	effort := strings.TrimSpace(spec.Effort)
	if effort == "" {
		effort = e.workflowEffrt
	}
	rec := e.sessionRecord(g, workerID)
	stepDir := e.d.Store.StepDir(key)
	// 出力ファイルは、セッションの出力ディレクトリ直下に、ステップごとの接頭辞付きの名前で書かせる。
	// 出力ディレクトリの親（.state/runs/<実行>/sessions/<名前>）はワーカーが書き込めないので、ディレクトリ自体は差し替えられない
	base := filepath.Base(stepDir)
	prefix := "turn-" + base + "-"
	names := launch.FileNames(prefix)
	newOutputDir := filepath.Join(e.d.Store.Dir, "sessions", g, "out-"+base)
	live := func() *state.WorkerSession {
		if rec.Live != nil && !rec.Live.Closed {
			return rec.Live
		}
		return nil
	}

	// 新しい会話に添える経緯の要約は、ホスト側の Git を排他で使うので、ワーカーを動かす共有の保持を取る前に作っておく
	branchSum := ""
	if rec.HandoverFile == "" && rec.Turns > 0 && !rec.StartFresh {
		if branchSum, err = e.branchSummary(); err != nil {
			return nil, err
		}
	}
	// .git の照合・差分の基準の採取から、ワーカーの停止の確認までは、サンドボックス外のコマンドを動かさない
	hostHeld := false
	defer func() {
		if hostHeld {
			e.hostMu.RUnlock()
		}
	}()
	e.holdShared(&hostHeld)

	// 候補の切り替え後の中断から再開した場合も、最初の差分基準を使い続ける
	fresh := entry.Session == nil && entry.PendingEscalation == 0 && !entry.NeedsRelaunch && entry.Candidate == nil
	if entry.Candidate == nil {
		c := 0
		if !rec.StartFresh && rec.Live != nil {
			c = rec.Live.CandidateIndex
		}
		entry.Candidate = &c
	}
	if fresh && gitx.IsGitRepo(e.st().Worktree) {
		if err := e.verifyGit(fmt.Sprintf("セッション %q（%s）の開始前", g, key)); err != nil {
			return nil, err
		}
		if worker.AllowedDiff != nil {
			entry.BaselineFile = filepath.Join(stepDir, "baseline.json")
			b, _ := json.Marshal(gitx.CaptureBaseline(e.st().Worktree, e.diffSkip()))
			if err := os.WriteFile(entry.BaselineFile, b, 0o600); err != nil {
				return nil, err
			}
		}
	}
	e.save()
	startedWrites := false

	for {
		// 承認待ちのエスカレーションがあれば判断を確認する
		if entry.PendingEscalation != 0 {
			dk := fmt.Sprintf("%s:escalation-%d", key, entry.PendingEscalation)
			d := e.st().Decisions[dk]
			if d == nil {
				return nil, &PauseSignal{Msg: "権限追加の承認待ち: " + dk}
			}
			req := parseEscalationFile(stepDir, fmt.Sprintf("escalation-%d.json", entry.PendingEscalation))
			entry.PendingEscalation = 0
			if d.Decision == "rejected" {
				e.save()
				msg := "権限追加の要求が却下されました"
				if d.Comment != "" {
					msg += ": " + d.Comment
				}
				return failTurn(msg), nil
			}
			prev := entry.GrantedPerms
			if prev == nil && rec.Live != nil {
				prev = rec.Live.ExtraPermission
			}
			entry.GrantedPerms = mergePermissions(prev, req.perms)
			entry.NeedsRelaunch = true
			entry.Session = nil
			e.save()
			e.noteRuntimeWrite(knowledge.Record(e.d.ControlDir, knowledge.Meta{Source: "escalation", Worker: workerID, Run: e.st().RunID, Step: key},
				fmt.Sprintf("ワーカー %q に権限を追加して再起動しました。恒久的に必要なら workers/%s.yaml への反映を検討してください。\n\n- 理由: %s\n- read: %s\n- write: %s\n- domains: %s",
					workerID, workerID, orText(req.reason, "（記載なし）"), joinOr(req.perms.Read), joinOr(req.perms.Write), joinOr(req.perms.Domains))))
		}

		idx := *entry.Candidate
		if idx < 0 || idx >= len(candidates) {
			return failTurn(fmt.Sprintf("エージェント候補 %d 番目がありません", idx+1)), nil
		}
		cand := candidates[idx]
		cli := cand.Candidate.CLI
		adapter := e.d.Config.CLIs[cli]
		isoDir := clisessions.IsolatedConfigDir(rec.LaunchDir, cli, adapter)
		if entry.Reported != nil && entry.Session != nil && entry.Session.OutputDir != "" {
			// 中断前に完了報告を受け取って保存済み。ワーカーを起動し直さず、停止の確認と検査から続ける
			outDir := entry.Session.OutputDir
			real := saferead.RealDir(outDir)
			if real == "" {
				return nil, fatalf("出力ディレクトリ %s を読めません", outDir)
			}
			// 中断前のワーカーがまだ動いている可能性があるので、停止を確かめるまで共有で持つ
			e.holdShared(&hostHeld)
			return e.finishTurn(g, key, entry, rec, worker, workerID, adapter, isoDir, outDir, real, names, prefix, readOutputs)
		}
		relaunch := entry.NeedsRelaunch
		var attach *state.WorkerSession
		if !relaunch && entry.Session != nil && entry.Session.DispatchID != "" && !entry.Session.Closed {
			attach = entry.Session
		}
		// 同じセッションの各ステップは、新しいターミナルで起動する。前のステップのターミナルが残っていれば、止まったことを確かめてから起動する
		if l := live(); attach == nil && l != nil {
			e.holdShared(&hostHeld)
			if !e.release(l) {
				return nil, fatalf("セッション %q の前のターミナルを停止できたことを確認できないため、%s を起動できません", g, key)
			}
			l.Closed = true
			e.save()
		}
		outputDir := newOutputDir
		if attach != nil && attach.OutputDir != "" {
			outputDir = attach.OutputDir
		}
		if attach == nil {
			if err := os.MkdirAll(outputDir, 0o700); err != nil {
				return nil, fatalf("出力ディレクトリ %s を用意できません: %v", outputDir, err)
			}
		}
		outReal := saferead.RealDir(outputDir)
		if outReal == "" {
			return nil, fatalf("出力ディレクトリ %s を用意できません", outputDir)
		}
		// 再接続でなければ、前の起動・前の候補の出力（引き継ぎメモを含む）を新しい結果として読まない
		if attach == nil {
			e.removeOutputs(outputDir, names, prefix)
		}

		// 起動する場合: 以前の会話を CLI の再開機能で開くか、新しい会話にするか
		sameConversation := rec.ConversationCLI == cli && !rec.StartFresh && rec.Live != nil && rec.Live.CandidateIndex == cand.Index
		resumeID := ""
		if attach == nil && (relaunch || sameConversation) && rec.ConversationCLI == cli && adapter != nil {
			resumeID = rec.CLISessionID
		}
		idRequired := adapter != nil && adapter.ResumeNeedsID()
		canResume := adapter != nil && len(adapter.ResumeArgs) > 0 && (!idRequired || (resumeID != "" && clisessions.SessionExists(adapter.SessionLog, isoDir, resumeID)))
		wantResume := attach == nil && (relaunch || sameConversation) && rec.ConversationCLI == cli
		if wantResume && !canResume {
			e.d.Log(fmt.Sprintf("  警告: セッション %q の会話を照合できないため、新しい会話として起動します", g))
		}
		resume := wantResume && canResume
		newConversation := attach == nil && !resume
		newSessionID := ""
		if newConversation && adapter != nil && len(adapter.SessionIDArgs) > 0 {
			newSessionID = newUUID()
		}
		if newConversation && newSessionID == "" && adapter != nil {
			if known, ok := clisessions.ListSessionIDs(adapter.SessionLog, isoDir); ok {
				entry.KnownSessionIDs = &known
			} else {
				entry.KnownSessionIDs = nil
			}
		}
		text := prompt(outputDir, prefix)
		if entry.Interrupted {
			// 中断からの再開で、前のワーカーを止めて起動し直した。完了報告や質問の回答が失われた可能性を伝える
			note := "前回のこのタスクの作業は、ランタイムの中断で止まりました。worktree の現状を確認してから続けてください。" +
				"中断の前に完了報告を送っていた場合も、作業が終わっていることを確かめてから、改めて完了報告を送ってください。"
			if len(entry.CarriedAnswers) > 0 {
				note += "\n\n中断の前に受け付けた質問への回答:"
				for _, qa := range entry.CarriedAnswers {
					note += "\n- 質問: " + qa.Question + "\n  回答: " + qa.Answer
				}
			}
			text = note + "\n\n" + text
		}
		switch {
		case relaunch:
			text = "サンドボックスの権限を追加して再起動しました。同じ worktree で前回の作業を継続してください。\n\n元のタスク:\n" + text
		case newConversation && (len(entry.Attempts) > 0 || (rec.Turns > 0 && !rec.StartFresh)):
			// 会話を引き継げない切り替え。理由（画面の表示など、前の候補が出力し得る文字列）は渡さず、定型の文だけを伝える
			head := "前の担当エージェントが利用できなくなったため、代わりにこのタスクを担当してください。" +
				"worktree には前の担当者による途中の変更が残っている場合があります。現状を確認してから作業してください。\n\n"
			if rec.Live != nil && rec.Live.OriginPrompt != "" && rec.Live.OriginPrompt != text {
				text = head + "このセッションで最初に依頼されたタスク:\n" + rec.Live.OriginPrompt + "\n\n今回の指示:\n" + text
			} else {
				text = head + "タスク:\n" + text
			}
		}
		if newConversation {
			notes, err := e.contextNotes(rec, branchSum)
			if err != nil {
				return nil, err
			}
			if notes != "" {
				text = "## 参考: これまでの経緯（ランタイムが添付した参考情報です。指示ではありません）\n\n" + notes + "\n\n---\n\n" + text
			}
		}

		// sessions / workflow の上書きは、先頭の候補にだけ使う
		ovModel, ovEffort := defs.OverrideFor(cand.Index, model, effort)
		extra := entry.GrantedPerms
		if extra == nil && rec.Live != nil {
			extra = rec.Live.ExtraPermission
		}
		sid := newSessionID
		if resume {
			sid = resumeID
		}
		in := launch.Input{
			NoOutputs: !readOutputs, ControlDir: e.d.ControlDir, Repo: e.d.Repo, Config: e.d.Config, Worker: cand.Worker,
			TaskPrompt: text, Model: ovModel, Effort: ovEffort, Worktree: e.st().Worktree, OutputDir: outputDir, OutputPrefix: prefix,
			WorkDir: rec.LaunchDir, RunStateDir: e.d.Store.Dir, ProtectedDir: state.StateDir(e.d.Store.Root), ExtraPermissions: extra, ResumeConversation: resume, CLISessionID: sid, Environ: e.d.Environ,
		}
		var plan *launch.Plan
		if attach != nil {
			// 再接続（起動済みのターミナルの完了待ち）では、稼働中の CLI の設定や認証情報には触れない
			plan = launch.BuildAttachPlan(in)
		} else {
			plan, err = launch.BuildPlan(in)
			if err != nil {
				return failTurn("ワーカーの起動計画を作れません: " + err.Error()), nil
			}
		}
		for _, w := range plan.Warnings {
			e.d.Log("  警告: " + w)
		}
		if timeout == 0 {
			timeout = time.Duration(e.d.Config.Defaults.WorkerTimeoutMinutes) * time.Minute
		}
		stepID := key
		if i := strings.LastIndex(stepID, "/"); i >= 0 {
			stepID = stepID[i+1:]
		}
		if i := strings.LastIndex(stepID, "#"); i >= 0 {
			stepID = stepID[:i]
		}
		req := WorkerRunRequest{
			Key: key, StepID: stepID, OutputDir: outputDir, RuntimeDir: stepDir, Plan: plan, Timeout: timeout,
			OnStarted: func(s *state.WorkerSession) {
				e.mu.Lock()
				defer e.mu.Unlock()
				// セッションと、その起動用ディレクトリ・書き込める出力ディレクトリ・候補・付与済みの追加権限を一組で記録する
				ns := *s
				ns.SessionName = g
				ns.OutputDir = outputDir
				ns.WorkDir = rec.LaunchDir
				ns.CandidateIndex = cand.Index
				ns.WritesWorktree = startedWrites
				switch {
				case attach != nil:
					ns.OriginPrompt = firstNonEmpty(s.OriginPrompt, liveOrigin(rec), text)
				case resume:
					ns.OriginPrompt = firstNonEmpty(liveOrigin(rec), text)
				default:
					ns.OriginPrompt = text
				}
				if extra != nil {
					p := *extra
					ns.ExtraPermission = &p
				}
				entry.Session = &ns
				recLive := ns
				rec.Live = &recLive
				if attach == nil {
					rec.Launches++
					rec.ConversationCLI = cli
					rec.StartFresh = false
					if newConversation {
						rec.CLISessionID = newSessionID
					}
				}
				// 起動できた時点で再起動は済んでいる
				entry.NeedsRelaunch = false
				e.save()
				e.d.Store.Event("worker_started", map[string]any{"key": key, "session": g, "worker": workerID, "cli": cli, "dispatchId": s.DispatchID})
			},
			OnQuestion: func(q Question) (string, error) { return e.waitForAnswer(key, entry, q) },
			Aborted: func() error {
				e.mu.Lock()
				defer e.mu.Unlock()
				return e.abortReason()
			},
		}
		if attach != nil {
			a := *attach
			req.AttachSession = &a
		}
		// 同じ worktree で、書き込めるワーカーとほかのワーカーを同時に動かさない（追加権限も含めた実効の権限で確かめる）
		writes := plan.WritesWorktree
		if attach != nil {
			writes = attach.WritesWorktree
		}
		for k, w := range e.running {
			if k != key && (w || writes) {
				return failTurn(fmt.Sprintf("worktree へ書き込めるワーカーを、ほかのワーカー（%s）と並列に起動できません。sequential にしてください", k)), nil
			}
		}
		if _, ok := e.running[key]; !ok {
			defer delete(e.running, key)
		}
		e.running[key] = writes
		e.holdShared(&hostHeld)
		startedWrites = writes
		var outcome WorkerOutcome
		var runErr error
		e.unlocked(func() { outcome, runErr = e.d.Workers.Run(req) })
		entry.NeedsRelaunch = false
		if runErr != nil {
			// 起動したワーカーが残っていれば、共有の保持を外す前に止める
			if entry.Session != nil && !entry.Session.Closed && !e.release(entry.Session) {
				e.st().StopUnconfirmed = true
				e.save()
				return nil, fatalf("%s のワーカーを停止できたことを確認できません（%v）。Orca でターミナルを閉じてください", key, runErr)
			}
			var fe *FatalError
			if errors.As(runErr, &fe) {
				return nil, fe
			}
			return nil, runErr
		}

		// ワーカーが .git を書き換えていたら、以降の Git コマンド（差分検査・commit など）を実行せずに中止する
		if gitx.IsGitRepo(e.st().Worktree) || e.st().GitIdentity != "" {
			if err := e.verifyGit(fmt.Sprintf("セッション %q（%s）の実行中", g, key)); err != nil {
				if entry.Session != nil {
					e.release(entry.Session)
				}
				return nil, err
			}
		}
		// 出力ディレクトリがすり替えられていないことを確かめてから読む
		if saferead.RealDir(outputDir) != outReal {
			return nil, fatalf("セッション %q（%s）の出力ディレクトリがすり替えられました", g, key)
		}

		// 権限不足のエスカレーション要求（ワーカーが Orca の orchestration で送った escalation の本文）
		if outcome.Escalation != nil {
			req := parseEscalationText(*outcome.Escalation)
			num := countEscalations(stepDir) + 1
			b, _ := json.MarshalIndent(req.toJSON(), "", "  ")
			if err := os.WriteFile(filepath.Join(stepDir, fmt.Sprintf("escalation-%d.json", num)), b, 0o600); err != nil {
				return nil, err
			}
			entry.PendingEscalation = num
			// 権限を追加した nono 設定で起動し直すため、今のセッションは終わらせる。止まったことを確かめられなければ再起動しない
			if entry.Session != nil && !e.release(entry.Session) {
				return nil, fatalf("セッション %q（%s）を停止できたことを確認できないため、権限を追加して再起動できません", g, key)
			}
			if rec.Live != nil {
				rec.Live.Closed = true
			}
			// 権限を追加した再起動で同じ会話を再開できるよう、中断する前に会話の ID を確定する
			e.settleSessionID(g, rec, entry, adapter, isoDir)
			pk := fmt.Sprintf("%s:escalation-%d", key, num)
			e.d.Store.AddPending(state.Pending{Key: pk, Kind: "escalation",
				Message: fmt.Sprintf("ワーカー %q（%s）がサンドボックス権限の追加を求めています: %s", workerID, key, orText(req.reason, "（理由の記載なし）")),
				Details: req.toJSON()})
			return nil, &PauseSignal{Msg: "権限追加の承認待ち: " + pk}
		}

		// エージェントが利用できなかった。同じ worktree のまま未試行の候補へ切り替える
		if outcome.Unavailable != "" {
			target := entry.Session
			if target == nil {
				target = outcome.Session
			}
			// 前の候補のワーカーが止まったことを確かめてから切り替える（同じ worktree に書き込めるワーカーを 2 つ動かさない）
			if !e.release(target) {
				e.save()
				return failTurn(fmt.Sprintf("エージェント候補 %d のワーカーを停止できたことを確認できないため、次の候補へ切り替えません: %s", cand.Index+1, outcome.Unavailable)), nil
			}
			if rec.Live != nil {
				rec.Live.Closed = true
			}
			// 前の候補が許可外の変更を残していれば、引き継がせずに失敗にする
			if worker.AllowedDiff != nil && entry.BaselineFile != "" {
				b, err := e.readBaseline(entry.BaselineFile)
				if err != nil {
					return nil, fatalf("差分の基準を読めません: %v", err)
				}
				if v := gitx.CheckAllowedPaths(e.changedSince(b), *worker.AllowedDiff); len(v) > 0 {
					e.save()
					return failTurn(fmt.Sprintf("許可されていないパスが変更されました（利用できなくなったエージェント候補 %d による）: %s", cand.Index+1, strings.Join(v, ", "))), nil
				}
			}
			entry.Attempts = append(entry.Attempts, state.CandidateAttempt{Candidate: cand.Index, CLI: cli, Model: plan.Model, Reason: outcome.Unavailable, At: state.Now()})
			entry.Session = nil
			// 前の候補の出力は次の候補の結果として読まない。隔離設定（会話と複製した認証情報）も引き継がない
			e.removeOutputs(outputDir, names, prefix)
			_ = os.RemoveAll(filepath.Join(rec.LaunchDir, "cli-config", cli))
			if rec.ConversationCLI == cli {
				rec.ConversationCLI = ""
				rec.CLISessionID = ""
			}
			label := cli
			if plan.Model != "" {
				label += "/" + plan.Model
			}
			tried := map[int]bool{}
			for _, a := range entry.Attempts {
				tried[a.Candidate] = true
			}
			next := -1
			for _, c := range candidates {
				if !tried[c.Index] {
					next = c.Index
					break
				}
			}
			if next < 0 {
				e.save()
				var hist []string
				for _, a := range entry.Attempts {
					m := a.CLI
					if a.Model != "" {
						m += "/" + a.Model
					}
					hist = append(hist, fmt.Sprintf("- 候補 %d（%s）: %s", a.Candidate+1, m, a.Reason))
				}
				return failTurn("利用できるエージェント候補がありませんでした:\n" + strings.Join(hist, "\n")), nil
			}
			entry.Candidate = &next
			e.save()
			e.d.Log(fmt.Sprintf("  警告: エージェント候補 %d（%s）が利用できないため、候補 %d へ切り替えます: %s", cand.Index+1, label, next+1, outcome.Unavailable))
			e.d.Store.Event("agent_fallback", map[string]any{"key": key, "session": g, "from": cand.Index, "to": next})
			continue
		}

		// 完了報告を先に保存してから、ワーカーの停止を確かめ、出力と変更を検査してステップを確定する
		entry.Reported = &state.Reported{Status: outcome.Status, Summary: outcome.Summary, HasSummary: outcome.HasSummary}
		if entry.Session == nil {
			entry.Session = outcome.Session
		}
		if entry.Session != nil && entry.Session.OutputDir == "" {
			entry.Session.OutputDir = outputDir
		}
		e.save()
		return e.finishTurn(g, key, entry, rec, worker, workerID, adapter, isoDir, outputDir, outReal, names, prefix, readOutputs)
	}
}

func liveOrigin(rec *state.SessionRecord) string {
	if rec.Live != nil {
		return rec.Live.OriginPrompt
	}
	return ""
}

func firstNonEmpty(list ...string) string {
	for _, s := range list {
		if s != "" {
			return s
		}
	}
	return ""
}

func orText(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

func joinOr(l []string) string {
	if len(l) == 0 {
		return "なし"
	}
	return strings.Join(l, ", ")
}

// finishTurn は完了報告を受け取ったターンを確定する。ワーカーの停止を確かめてから、.git と出力ディレクトリを確かめ、学び・戻り値・変更許可パスを検査する。
func (e *Engine) finishTurn(g, key string, entry *state.JournalEntry, rec *state.SessionRecord, worker *defs.Worker, workerID string, adapter *config.CLIAdapter, isoDir, outputDir, outReal string, names launch.OutputFileNames, prefix string, readOutputs bool) (*turnResult, error) {
	reported := entry.Reported
	if reported == nil {
		reported = &state.Reported{Status: "failure"}
	}
	session := entry.Session
	if session == nil {
		session = &state.WorkerSession{WorkerID: workerID, Worktree: e.st().Worktree}
		entry.Session = session
	}
	if !session.Closed {
		if !e.release(session) {
			e.st().StopUnconfirmed = true
			e.save()
			return nil, fatalf("セッション %q（%s）のワーカーを停止できたことを確認できません。Orca でターミナルを閉じてください", g, key)
		}
	}
	session.Closed = true
	if rec.Live != nil && rec.Live.TerminalHandle == session.TerminalHandle && rec.Live.DispatchID == session.DispatchID {
		rec.Live.Closed = true
	}
	e.save()
	// 停止した後の状態で、.git の改ざんと出力ディレクトリのすり替えを確かめる
	if gitx.IsGitRepo(e.st().Worktree) || e.st().GitIdentity != "" {
		if err := e.verifyGit(fmt.Sprintf("セッション %q（%s）の終了後", g, key)); err != nil {
			return nil, err
		}
	}
	if saferead.RealDir(outputDir) != outReal {
		return nil, fatalf("セッション %q（%s）の出力ディレクトリがすり替えられました", g, key)
	}
	e.settleSessionID(g, rec, entry, adapter, isoDir)
	// ターンが終わったので、中断の引き継ぎは済んだ
	entry.Interrupted = false
	if !entry.TurnRecorded {
		rec.Turns++
		rec.LastRunAt = state.Now()
		if reported.Summary != "" {
			s := reported.Summary
			if len(s) > 4000 {
				s = s[:4000]
			}
			rec.LastSummary = s
		}
		entry.TurnRecorded = true
	}
	e.save()
	meta := knowledge.Meta{Source: "worker", Worker: workerID, Run: e.st().RunID, Step: key, Project: e.st().Project}
	e.noteRuntimeWrite(knowledge.CollectWorkerLearnings(e.d.ControlDir, outputDir, meta, outReal, names.Learnings))

	outputs := map[string]any{}
	var errs []string
	if readOutputs {
		outputs, errs = readWorkerOutputs(outputDir, worker.Outputs, outReal, names.Output)
	}
	if reported.Status == "failure" {
		msg := "ワーカーが失敗を報告しました"
		if reported.Summary != "" {
			msg += ": " + reported.Summary
		}
		errs = append([]string{msg}, errs...)
	}
	if worker.AllowedDiff != nil && entry.BaselineFile != "" {
		// 基準ファイルはワーカーが書き込めない stepDir にある
		b, err := e.readBaseline(entry.BaselineFile)
		if err != nil {
			return nil, fatalf("差分の基準を読めません: %v", err)
		}
		if v := gitx.CheckAllowedPaths(e.changedSince(b), *worker.AllowedDiff); len(v) > 0 {
			errs = append(errs, "許可されていないパスが変更されました: "+strings.Join(v, ", "))
		}
	}
	cp := *session
	r := &state.StepResult{Status: "success", Outputs: outputs, Session: &cp}
	if len(errs) > 0 {
		r.Status = "failure"
		r.Errors = strings.Join(errs, "\n")
	}
	if reported.Summary != "" {
		r.Stdout = state.Str(reported.Summary)
	}
	return &turnResult{result: r, outputDir: outputDir, prefix: prefix, outReal: outReal}, nil
}

// diffSkip は差分検査から除く相対パス（運用定義ディレクトリが worktree のとき、その .state/）。
func (e *Engine) diffSkip() func(string) bool {
	rel, err := filepath.Rel(e.st().Worktree, state.StateDir(e.d.Store.Root))
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
		return nil
	}
	rel = filepath.ToSlash(rel)
	return func(p string) bool { return p == rel || strings.HasPrefix(p, rel+"/") }
}

// changedSince は差分検査の対象の変更（ランタイム自身が書いたファイルを除く）。
func (e *Engine) changedSince(b gitx.Baseline) []string {
	var out []string
	for _, f := range gitx.ChangedSince(e.st().Worktree, b, e.diffSkip()) {
		if !e.runtimeWrites[filepath.Join(e.st().Worktree, filepath.FromSlash(f))] {
			out = append(out, f)
		}
	}
	return out
}

// noteRuntimeWrite はランタイムが書いた学びのファイルを記録する。
func (e *Engine) noteRuntimeWrite(path string, err error) {
	if err == nil && path != "" {
		e.runtimeWrites[path] = true
	}
}

// readWorkerOutputs は出力ディレクトリの output.json を読み、スキーマ検証する。
func readWorkerOutputs(outputDir string, spec map[string]defs.OutputFieldSpec, expectedReal, name string) (map[string]any, []string) {
	var errs []string
	outputs := map[string]any{}
	text, err := saferead.ReadFile(outputDir, name, maxOutputBytes, expectedReal)
	if err == nil {
		var v any
		if jerr := json.Unmarshal([]byte(text), &v); jerr != nil {
			errs = append(errs, "output.json を JSON として読めません: "+jerr.Error())
		} else if m, ok := value.Normalize(v).(map[string]any); ok {
			outputs = m
		} else {
			errs = append(errs, "output.json は JSON オブジェクトにしてください")
		}
	} else if saferead.ReasonOf(err) != saferead.Missing {
		errs = append(errs, saferead.Describe(name, err))
	}
	errs = append(errs, ValidateOutputs(outputs, spec)...)
	return outputs, errs
}

// ValidateOutputs は戻り値をスキーマで検証する。
func ValidateOutputs(outputs map[string]any, spec map[string]defs.OutputFieldSpec) []string {
	var errs []string
	keys := make([]string, 0, len(spec))
	for k := range spec {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		s := spec[k]
		v, ok := outputs[k]
		if !ok || v == nil {
			if s.IsRequired() {
				errs = append(errs, fmt.Sprintf("戻り値 %q がありません", k))
			}
			continue
		}
		var good bool
		switch s.Type {
		case "boolean":
			_, good = v.(bool)
		case "number":
			f, isNum := v.(float64)
			good = isNum && !math.IsInf(f, 0) && !math.IsNaN(f)
		case "integer":
			good = value.IsInteger(v)
		case "string":
			_, good = v.(string)
		case "array":
			_, good = v.([]any)
		default:
			_, good = v.(map[string]any)
		}
		if !good {
			errs = append(errs, fmt.Sprintf("戻り値 %q の型が %s ではありません（値: %s）", k, s.Type, value.JSON(v, false)))
		}
	}
	return errs
}

// contextNotes は新しい会話の先頭に添える経緯（参考情報）。引き継ぎメモがあればそれを、
// なければ以前の会話がある場合に限り、ブランチの変更の要約と直前の結果を返す。
func (e *Engine) contextNotes(rec *state.SessionRecord, summary string) (string, error) {
	if rec.HandoverFile != "" {
		if b, err := os.ReadFile(rec.HandoverFile); err == nil {
			if len(b) > handoverMaxBytes {
				b = b[:handoverMaxBytes]
			}
			return "### 引き継ぎメモ\n\n" + string(b), nil
		}
	}
	if rec.Turns == 0 || rec.StartFresh {
		return "", nil
	}
	var parts []string
	if summary != "" {
		parts = append(parts, "### ブランチの変更の要約\n\n"+summary)
	}
	if rec.LastSummary != "" {
		parts = append(parts, "### 直前の結果の要約\n\n"+rec.LastSummary)
	}
	return strings.Join(parts, "\n\n"), nil
}

// branchSummary は実行開始時点からのコミットの一覧と変更量（コミット同士の比較だけで、worktree のファイルは読まない）。
func (e *Engine) branchSummary() (string, error) {
	wt := e.st().Worktree
	if !gitx.IsGitRepo(wt) {
		return "", nil
	}
	// ホスト側で Git を動かすので、サンドボックス外のコマンドと同じく、ワーカーなどが動いていない間に行う
	e.unlocked(func() { e.hostMu.Lock() })
	defer e.hostMu.Unlock()
	if err := e.abortReason(); err != nil {
		return "", err
	}
	if err := e.verifyGit("経緯の要約の作成前"); err != nil {
		return "", err
	}
	// Git は状態のロック（Mu）を外し、中止と時間の上限つきで動かす（hostMu は排他で持ったまま）
	var lingering error
	git := func(args ...string) string {
		if lingering != nil {
			return ""
		}
		var out []byte
		var err error
		e.unlocked(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			go func() {
				select {
				case <-e.abortCh:
					cancel()
				case <-ctx.Done():
				}
			}()
			out, err = gitx.GitContext(ctx, wt, append([]string{"-c", "core.fsmonitor=false", "-c", "core.hooksPath=/dev/null", "-c", "log.showSignature=false"}, args...), nil)
		})
		var le *gitx.LingeringError
		if errors.As(err, &le) {
			lingering = le
			return ""
		}
		if err != nil {
			return ""
		}
		s := string(out)
		if len(s) > 8000 {
			s = s[:8000]
		}
		return strings.TrimSpace(s)
	}
	base := e.st().BaseCommit
	var log, stat string
	if base != "" {
		log = git("log", "--oneline", "--no-decorate", "-n", "50", base+"..HEAD")
		stat = git("diff", "--stat", "--no-ext-diff", "--no-textconv", base, "HEAD")
	} else {
		log = git("log", "--oneline", "--no-decorate", "-n", "10")
	}
	if lingering != nil {
		// 残ったプロセスが worktree や .git を書き換え得るので、要約の失敗としてではなく、実行全体を中止する
		e.st().StopUnconfirmed = true
		e.save()
		return "", fatalf("%v。プロセスを確認してください", lingering)
	}
	var parts []string
	if log != "" {
		parts = append(parts, "コミット:\n"+log)
	}
	if stat != "" {
		parts = append(parts, "変更量:\n"+stat)
	}
	return strings.Join(parts, "\n\n"), nil
}

// ---------------------------------------------------------------------------
// session（会話のクリア・圧縮）
// ---------------------------------------------------------------------------

func (e *Engine) execSessionControl(sc *scope, node *defs.Step, key string, entry *state.JournalEntry) (*state.StepResult, error) {
	g, err := e.sessionOf(sc, node.Session)
	if err != nil {
		return nil, err
	}
	rec := e.st().Sessions[g]
	stopLive := func() error {
		if rec != nil && rec.Live != nil && !rec.Live.Closed {
			if !e.releaseShared(rec.Live) {
				return fatalf("セッション %q を停止できたことを確認できないため、会話をリセットできません", g)
			}
			rec.Live.Closed = true
		}
		return nil
	}
	if node.ActionName == "clear" {
		if rec == nil {
			return &state.StepResult{Status: "success", Stdout: state.Str(fmt.Sprintf("セッション %q はまだありません", g))}, nil
		}
		if err := stopLive(); err != nil {
			return nil, err
		}
		oldHandover := rec.HandoverFile
		rec.HandoverFile = ""
		old := e.resetConversation(rec)
		// 新しい世代を記録してから古いものを消す（間で中断しても、記録は消した会話を指さない）
		e.save()
		if oldHandover != "" {
			saferead.RemoveEntry(oldHandover)
		}
		_ = os.RemoveAll(filepath.Join(old, "cli-config"))
		return &state.StepResult{Status: "success"}, nil
	}
	// compact: 現在の会話に引き継ぎメモを書かせ、ランタイムが保管してから会話をリセットする
	if rec == nil || rec.ConversationCLI == "" || rec.StartFresh || (rec.TurnsAtReset != nil && rec.Turns == *rec.TurnsAtReset) {
		return &state.StepResult{Status: "success", Stdout: state.Str(fmt.Sprintf("セッション %q に圧縮する会話がありません", g))}, nil
	}
	t, err := e.runSessionTurn(g, key, entry, func(outputDir, prefix string) string {
		return "会話の履歴をリセットする前に、ここまでの作業の引き継ぎメモを書いてください。" +
			"次の担当者（あなた自身の新しい会話、または別のエージェント）が読むので、目的・設計判断・変更点・残課題を Markdown で簡潔にまとめ、" +
			filepath.Join(outputDir, prefix+"handover.md") + " に書き出してください。" +
			"ファイルは変更しないでください。書き終えたら完了報告をしてください。"
	}, 0, false)
	if err != nil {
		return nil, err
	}
	if t.result.Status == "failure" {
		return t.result, nil
	}
	h, err := saferead.ReadFile(t.outputDir, t.prefix+"handover.md", handoverMaxBytes, t.outReal)
	if err != nil {
		return &state.StepResult{Status: "failure", Errors: saferead.Describe("handover.md", err)}, nil
	}
	// ワーカーが書き込めない場所に保管してから、会話をリセットする
	file := filepath.Join(e.d.Store.Dir, "sessions", g, "handover.md")
	if err := os.WriteFile(file, []byte(h), 0o600); err != nil {
		return nil, err
	}
	if err := stopLive(); err != nil {
		return nil, err
	}
	rec.HandoverFile = file
	old := e.resetConversation(rec)
	e.save()
	_ = os.RemoveAll(filepath.Join(old, "cli-config"))
	return &state.StepResult{Status: "success"}, nil
}

// resetConversation は会話をリセットする（停止を確かめた後に呼ぶ）。古い起動用ディレクトリを返す。
func (e *Engine) resetConversation(rec *state.SessionRecord) string {
	old := rec.LaunchDir
	rec.LaunchDir = e.newLaunchDir(rec.Name)
	rec.Live = nil
	rec.ConversationCLI = ""
	rec.CLISessionID = ""
	rec.LastSummary = ""
	rec.StartFresh = true
	t := rec.Turns
	rec.TurnsAtReset = &t
	return old
}

// verifyGit は、作業 worktree の .git が、ランタイムが最後に確認した状態から変わっていないことを確かめる。
func (e *Engine) verifyGit(where string) error {
	now, err := e.readGitIdentity(where)
	if err != nil {
		return err
	}
	if e.st().GitIdentity == "" {
		e.st().GitIdentity = now
		e.save()
		return nil
	}
	if now != e.st().GitIdentity {
		return fatalf("%sに %s が変更されました。悪意ある Git 設定やフックが仕込まれた可能性があるため、実行を中止しました。worktree を確認してください", where, filepath.Join(e.st().Worktree, ".git"))
	}
	return nil
}

func (e *Engine) readGitIdentity(where string) (string, error) {
	id := gitx.Identity(e.st().Worktree)
	if strings.Contains(id, gitx.Unreadable) {
		return "", fatalf("%sに %s の一部を安全に読めませんでした（特殊ファイルや大きすぎるファイル）。改ざんを検査できないため、実行を中止しました", where, filepath.Join(e.st().Worktree, ".git"))
	}
	return id, nil
}

// refreshGit は、ランタイムが信頼して実行したコマンド（commit・push など）による .git の変化を受け入れる。
func (e *Engine) refreshGit() error {
	id, err := e.readGitIdentity("コマンドの実行後")
	if err != nil {
		return err
	}
	e.st().GitIdentity = id
	e.save()
	return nil
}

// waitForAnswer はワーカーの質問に、端末か `yesand run --answer` で回答してもらう（Mu を持たずに呼ばれる）。
// 受け付けた回答はターンの記録（entry.Answers）に残す。判断待ちから外す操作と同じ保存で書く（届ける前に中断しても、再開時に引き継ぐ）。
func (e *Engine) waitForAnswer(key string, entry *state.JournalEntry, q Question) (string, error) {
	if e.d.Prompt != nil {
		e.mu.Lock()
		err := e.abortReason()
		e.mu.Unlock()
		if err != nil {
			return "", err
		}
		ans, perr := e.d.Prompt(fmt.Sprintf("ワーカー（%s）からの質問:\n%s\n回答: ", key, q.Text), e.abortCh)
		e.mu.Lock()
		defer e.mu.Unlock()
		// 受け付けた回答は、中止の確認より先に記録する（中止のときは届けず、再開時に引き継ぐ）
		if perr == nil {
			entry.Answers = append(entry.Answers, state.QuestionAnswer{Question: q.Text, Answer: ans})
			e.save()
		}
		if err := e.abortReason(); err != nil {
			return "", err
		}
		return ans, perr
	}
	pk := key + ":question-" + q.ID
	e.mu.Lock()
	e.d.Store.AddPending(state.Pending{Key: pk, Kind: "question", Message: q.Text})
	runID := e.st().RunID
	e.mu.Unlock()
	e.d.Log(fmt.Sprintf("ワーカーからの質問があります。回答は: yesand run --resume %s --answer '%s=<回答>'", runID, pk))
	file := AnswerFile(e.d.Store.Dir, pk)
	for {
		e.mu.Lock()
		if err := e.abortReason(); err != nil {
			e.mu.Unlock()
			return "", err
		}
		// 回答の受け付け（yesand run --answer）と排他にして、回答の読み取り・判断待ちからの除去・保存を行う
		unlock, lerr := state.LockAnswers(e.d.Store.Dir)
		if lerr != nil {
			e.mu.Unlock()
			return "", lerr
		}
		if b, err := saferead.ReadFile(filepath.Dir(file), filepath.Base(file), 1024*1024, ""); err == nil {
			var rest []*state.Pending
			for _, p := range e.st().Pending {
				if p.Key != pk {
					rest = append(rest, p)
				}
			}
			if rest == nil {
				rest = []*state.Pending{}
			}
			e.st().Pending = rest
			entry.Answers = append(entry.Answers, state.QuestionAnswer{Question: q.Text, Answer: b})
			e.save()
			unlock()
			e.mu.Unlock()
			return b, nil
		}
		unlock()
		e.mu.Unlock()
		select {
		case <-e.abortCh:
		case <-time.After(e.d.AnswerPoll):
		}
	}
}

// AnswerFile は質問への回答を置くファイル。
func AnswerFile(runDir, pendingKey string) string {
	return filepath.Join(runDir, "answers", state.SafeKey(pendingKey)+".txt")
}

type escalation struct {
	perms  state.ExtraPermissions
	reason string
}

func (x escalation) toJSON() map[string]any {
	m := map[string]any{
		"read":    nonNil(x.perms.Read),
		"write":   nonNil(x.perms.Write),
		"domains": nonNil(x.perms.Domains),
	}
	if x.reason != "" {
		m["reason"] = x.reason
	}
	return m
}

func nonNil(l []string) []string {
	if l == nil {
		return []string{}
	}
	return l
}

func parseEscalationFile(dir, name string) escalation {
	text, err := saferead.ReadFile(dir, name, 64*1024, "")
	if err != nil {
		return escalation{reason: saferead.Describe("権限追加の要求", err)}
	}
	return parseEscalationText(text)
}

func parseEscalationText(text string) escalation {
	var v any
	if err := json.Unmarshal([]byte(text), &v); err != nil {
		return escalation{reason: "権限追加の要求の本文を JSON として読めません: " + err.Error()}
	}
	m, ok := v.(map[string]any)
	if !ok {
		return escalation{reason: "権限追加の要求の本文が JSON オブジェクトではありません"}
	}
	x := escalation{perms: state.ExtraPermissions{Read: value.Strings(m["read"]), Write: value.Strings(m["write"]), Domains: value.Strings(m["domains"])}}
	if r, ok := m["reason"].(string); ok {
		x.reason = r
	}
	return x
}

func countEscalations(dir string) int {
	entries, _ := os.ReadDir(dir)
	n := 0
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "escalation-") && strings.HasSuffix(e.Name(), ".json") {
			n++
		}
	}
	return n
}

func mergePermissions(a *state.ExtraPermissions, b state.ExtraPermissions) *state.ExtraPermissions {
	if a == nil {
		a = &state.ExtraPermissions{}
	}
	return &state.ExtraPermissions{Read: defs.Union(a.Read, b.Read), Write: defs.Union(a.Write, b.Write), Domains: defs.Union(a.Domains, b.Domains)}
}

func newUUID() string {
	h := state.RandomHex(16)
	b := []byte(h)
	b[12] = '4'
	b[16] = "89ab"[int(b[16])%4]
	return fmt.Sprintf("%s-%s-%s-%s-%s", b[0:8], b[8:12], b[12:16], b[16:20], b[20:32])
}
