// Package state は、実行状態（.state/runs/<run_id>/state.json）の永続化を行う。
//
// エンジンは各ステップ実行を「実行キー」（呼び出し階層 + ステップ ID + 出現回数）で記録する。
// 中断後の再開時はワークフローを先頭から解釈し直し、記録済みのキーは結果を再生して実行を省略する。
package state

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"sync"
	"syscall"
	"time"

	"github.com/et8x8/melon/internal/saferead"
)

// ExtraPermissions はエスカレーションで承認された追加権限。
type ExtraPermissions struct {
	Read    []string `json:"read,omitempty"`
	Write   []string `json:"write,omitempty"`
	Domains []string `json:"domains,omitempty"`
}

// WorkerSession は起動したワーカーのセッション。
type WorkerSession struct {
	SessionName     string            `json:"sessionName,omitempty"`
	WorkerID        string            `json:"workerId"`
	CLI             string            `json:"cli"`
	CandidateIndex  int               `json:"candidateIndex,omitempty"`
	OriginPrompt    string            `json:"originPrompt,omitempty"`
	DispatchID      string            `json:"dispatchId,omitempty"`
	TaskID          string            `json:"taskId,omitempty"`
	TerminalHandle  string            `json:"terminalHandle,omitempty"`
	Worktree        string            `json:"worktree"`
	OutputDir       string            `json:"outputDir,omitempty"`
	WorkDir         string            `json:"workDir,omitempty"`
	ExtraPermission *ExtraPermissions `json:"extraPermissions,omitempty"`
	Closed          bool              `json:"closed,omitempty"`
	// WritesWorktree はこのワーカーが worktree へ書き込めるか（再接続時の並列実行の検査に使う）。
	WritesWorktree bool   `json:"writesWorktree,omitempty"`
	FakeSessionID  string `json:"fakeSessionId,omitempty"`
}

// StepResult はステップの実行結果。
type StepResult struct {
	Status    string                 `json:"status"` // success | failure | skipped
	ExitCode  *int                   `json:"exit_code,omitempty"`
	Stdout    *string                `json:"stdout,omitempty"`
	Stderr    *string                `json:"stderr,omitempty"`
	Outputs   map[string]any         `json:"outputs,omitempty"`
	Errors    string                 `json:"errors,omitempty"`
	Session   *WorkerSession         `json:"session,omitempty"`
	Children  map[string]*StepResult `json:"children,omitempty"`
	Aggregate string                 `json:"aggregate,omitempty"`
	// Path は group で実際に実行した子の ID（実行した順）。再開時の再生で、条件や遷移を決め直さずに子の記録をたどるために使う。
	Path []string `json:"path,omitempty"`
}

// Ctx は式から参照する値（steps.<id>.*）にする。
func (r *StepResult) Ctx() map[string]any {
	m := map[string]any{"status": r.Status}
	if r.ExitCode != nil {
		m["exit_code"] = float64(*r.ExitCode)
	}
	if r.Stdout != nil {
		m["stdout"] = *r.Stdout
	}
	if r.Stderr != nil {
		m["stderr"] = *r.Stderr
	}
	if r.Outputs != nil {
		m["outputs"] = r.Outputs
	}
	if r.Errors != "" {
		m["errors"] = r.Errors
	}
	if r.Aggregate != "" {
		m["aggregate"] = r.Aggregate
	}
	if r.Children != nil {
		ch := map[string]any{}
		for k, v := range r.Children {
			ch[k] = v.Ctx()
		}
		m["children"] = ch
	}
	return m
}

// Str は文字列のポインタを返す。
func Str(s string) *string { return &s }

// Int は整数のポインタを返す。
func Int(i int) *int { return &i }

// CandidateAttempt は利用できなかったエージェント候補の記録。
type CandidateAttempt struct {
	Candidate int    `json:"candidate"`
	CLI       string `json:"cli"`
	Model     string `json:"model,omitempty"`
	Reason    string `json:"reason"`
	At        string `json:"at"`
}

// Reported はワーカーから受け取った完了報告。
type Reported struct {
	Status  string `json:"status"`
	Summary string `json:"summary,omitempty"`
	// HasSummary は summary が送られたか。
	HasSummary bool `json:"hasSummary,omitempty"`
}

// JournalEntry はステップ実行 1 回の記録。
// Transition は、ステップの結果から選んだ遷移（Next・Finish とも空なら、遷移の指定がなく既定に従った）。
type Transition struct {
	Next   string `json:"next,omitempty"`
	Finish string `json:"finish,omitempty"`
}

// JournalEntry はステップ 1 回の実行の記録。
type JournalEntry struct {
	Key               string            `json:"key"`
	StepID            string            `json:"stepId"`
	Type              string            `json:"type"`
	Status            string            `json:"status"` // started | done
	StartedAt         string            `json:"startedAt"`
	FinishedAt        string            `json:"finishedAt,omitempty"`
	Result            *StepResult       `json:"result,omitempty"`
	Reported          *Reported         `json:"reported,omitempty"`
	TurnRecorded      bool              `json:"turnRecorded,omitempty"`
	Session           *WorkerSession    `json:"session,omitempty"`
	BaselineFile      string            `json:"baselineFile,omitempty"`
	PendingEscalation int               `json:"pendingEscalation,omitempty"`
	GrantedPerms      *ExtraPermissions `json:"grantedPermissions,omitempty"`
	NeedsRelaunch     bool              `json:"needsRelaunch,omitempty"`
	Counted           bool              `json:"counted,omitempty"`
	KnownSessionIDs   *[]string         `json:"knownSessionIds,omitempty"`
	Candidate         *int              `json:"candidate,omitempty"`
	// Chosen は、このステップの結果から選んだ遷移。再開時は選び直さずにこれを使う（その後に状態が変わっても経路を変えない）。
	Chosen *Transition `json:"chosen,omitempty"`
	// Interrupted は、このターンのワーカーを中断からの再開時に止めたこと（次の起動で、中断を伝える）。
	Interrupted bool `json:"interrupted,omitempty"`
	// CarriedAnswers は、中断前に回答を受け付けて、まだワーカーへ届けていなかった質問と回答（次の起動のプロンプトで引き継ぐ）。
	CarriedAnswers []QuestionAnswer `json:"carriedAnswers,omitempty"`
	// Answers は、このターンで受け付けた質問と回答。
	Answers []QuestionAnswer `json:"answers,omitempty"`
	// DroppedQuestions は、中断前に回答がないまま取り下げた質問（判断待ちのキー）。
	DroppedQuestions []string           `json:"droppedQuestions,omitempty"`
	Attempts         []CandidateAttempt `json:"attempts,omitempty"`
}

// QuestionAnswer はワーカーの質問と人間の回答。
type QuestionAnswer struct {
	Question string `json:"question"`
	Answer   string `json:"answer"`
}

// Decision は人間の判断。
type Decision struct {
	Decision  string `json:"decision"` // approved | rejected
	Comment   string `json:"comment,omitempty"`
	DecidedAt string `json:"decidedAt"`
}

// Pending は人間の判断待ち。
type Pending struct {
	Key       string `json:"key"`
	Kind      string `json:"kind"` // approval | escalation | question
	Message   string `json:"message"`
	Details   any    `json:"details,omitempty"`
	CreatedAt string `json:"createdAt"`
}

// SessionRecord は名前付きセッションの記録（実行をまたいで引き継ぐ）。
type SessionRecord struct {
	Name            string         `json:"name"`
	WorkerID        string         `json:"workerId"`
	LaunchDir       string         `json:"launchDir"`
	Live            *WorkerSession `json:"live,omitempty"`
	ConversationCLI string         `json:"conversationCli,omitempty"`
	CLISessionID    string         `json:"cliSessionId,omitempty"`
	StartFresh      bool           `json:"startFresh,omitempty"`
	HandoverFile    string         `json:"handoverFile,omitempty"`
	Turns           int            `json:"turns"`
	LastRunAt       string         `json:"lastRunAt,omitempty"`
	LastSummary     string         `json:"lastSummary,omitempty"`
	Launches        int            `json:"launches"`
	TurnsAtReset    *int           `json:"turnsAtReset,omitempty"`
}

// SessionCount はこの実行の中でのセッションごとの実行回数と差し戻し回数。
type SessionCount struct {
	Runs    int `json:"runs"`
	Retries int `json:"retries"`
}

// WorktreeIdentity は Orca の worktree の識別子。
type WorktreeIdentity struct {
	InstanceID string `json:"instanceId"`
	Key        string `json:"key"`
}

// LaunchingTerminal は作ったが、まだセッションとして記録していないワーカーのターミナル。
type LaunchingTerminal struct {
	ID       string `json:"id"`
	Worktree string `json:"worktree"`
	Handle   string `json:"handle,omitempty"`
}

// Options は実行時オプション（再開時に同じ設定で動かすため）。
type Options struct {
	Executor     string `json:"executor"` // orca | fake
	FakeScenario string `json:"fakeScenario,omitempty"`
}

// ProjectRepo は対象プロジェクトとして解決した Orca のリポジトリ。
type ProjectRepo struct {
	ID           string `json:"id"`
	DisplayName  string `json:"displayName,omitempty"`
	CanonicalKey string `json:"canonicalKey,omitempty"`
	Path         string `json:"path"`
}

// RunState は実行状態。
type RunState struct {
	RunID      string         `json:"runId"`
	WorkflowID string         `json:"workflowId"`
	Status     string         `json:"status"` // running | waiting | succeeded | failed | interrupted
	Inputs     map[string]any `json:"inputs"`
	Worktree   string         `json:"worktree"`
	Project    string         `json:"project,omitempty"`
	// ProjectRepo は workspace.project を解決した Orca のリポジトリ（外部プロジェクトのときだけ）。
	ProjectRepo        *ProjectRepo              `json:"projectRepo,omitempty"`
	BaseCommit         string                    `json:"baseCommit,omitempty"`
	GitIdentity        string                    `json:"gitIdentity,omitempty"`
	CreatedAt          string                    `json:"createdAt"`
	UpdatedAt          string                    `json:"updatedAt"`
	PID                int                       `json:"pid,omitempty"`
	OrcaRunID          string                    `json:"orcaRunId,omitempty"`
	Active             []string                  `json:"active"`
	Journal            map[string]*JournalEntry  `json:"journal"`
	Decisions          map[string]*Decision      `json:"decisions"`
	Pending            []*Pending                `json:"pending"`
	Outputs            map[string]any            `json:"outputs,omitempty"`
	Error              string                    `json:"error,omitempty"`
	Sessions           map[string]*SessionRecord `json:"sessions,omitempty"`
	SessionCounts      map[string]*SessionCount  `json:"sessionCounts,omitempty"`
	ContinuedFrom      string                    `json:"continuedFrom,omitempty"`
	WorktreeCreated    bool                      `json:"worktreeCreated,omitempty"`
	WorktreeIdentity   *WorktreeIdentity         `json:"worktreeIdentity,omitempty"`
	StopUnconfirmed    bool                      `json:"stopUnconfirmed,omitempty"`
	LaunchingTerminals []LaunchingTerminal       `json:"launchingTerminals,omitempty"`
	Closed             bool                      `json:"closed,omitempty"`
	Options            Options                   `json:"options"`
}

// Now は現在時刻の ISO 8601 文字列。
func Now() string { return time.Now().UTC().Format("2006-01-02T15:04:05.000Z") }

// RandomHex はランダムな 16 進文字列（n バイト分）を返す。
func RandomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

// NewRunID は実行 ID を作る。
func NewRunID(workflowID string) string {
	return fmt.Sprintf("%s-%s-%s", time.Now().Format("20060102-150405"), workflowID, RandomHex(3))
}

var runIDRE = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// ValidRunID は実行 ID としてパスに使える文字だけかを返す。
func ValidRunID(id string) bool { return runIDRE.MatchString(id) && id != "." && id != ".." }

// StateDir は定義ディレクトリの .state。
func StateDir(root string) string { return filepath.Join(root, ".state") }

// RunsDir は実行状態の置き場。
func RunsDir(root string) string { return filepath.Join(StateDir(root), "runs") }

// RunDir は実行ごとの状態ディレクトリ。
func RunDir(root, runID string) string { return filepath.Join(RunsDir(root), runID) }

// Store は実行状態を保存する。Mu は状態を変更・保存する処理の排他（エンジンと Orca 実行器で共有する）。
type Store struct {
	Mu    sync.Mutex
	Root  string
	Dir   string
	State *RunState
}

// NewStore は状態ディレクトリを作って Store を返す。
func NewStore(root string, st *RunState) (*Store, error) {
	if !ValidRunID(st.RunID) {
		return nil, fmt.Errorf("不正な実行 ID です: %s", st.RunID)
	}
	dir := RunDir(root, st.RunID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if st.Journal == nil {
		st.Journal = map[string]*JournalEntry{}
	}
	if st.Decisions == nil {
		st.Decisions = map[string]*Decision{}
	}
	if st.Active == nil {
		st.Active = []string{}
	}
	if st.Pending == nil {
		st.Pending = []*Pending{}
	}
	if st.Inputs == nil {
		st.Inputs = map[string]any{}
	}
	return &Store{Root: root, Dir: dir, State: st}, nil
}

// ErrRunNotFound は実行の状態がないことを表す。
var ErrRunNotFound = errors.New("実行の状態が見つかりません")

// Load は実行状態を読み込む。
func Load(root, runID string) (*Store, error) {
	if !ValidRunID(runID) {
		return nil, fmt.Errorf("不正な実行 ID です: %s", runID)
	}
	st, err := readState(filepath.Join(RunDir(root, runID), "state.json"))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("実行 %s の状態が見つかりません: %w", runID, ErrRunNotFound)
		}
		return nil, err
	}
	return NewStore(root, st)
}

func readState(file string) (*RunState, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	st := &RunState{}
	if err := json.Unmarshal(data, st); err != nil {
		return nil, fmt.Errorf("%s を読めません: %w", file, err)
	}
	return st, nil
}

// List は全実行の状態を作成順に返す（壊れた状態は除く）。
func List(root string) []*RunState {
	entries, err := os.ReadDir(RunsDir(root))
	if err != nil {
		return nil
	}
	var out []*RunState
	for _, e := range entries {
		if !e.IsDir() || !ValidRunID(e.Name()) {
			continue
		}
		st, err := readState(filepath.Join(RunsDir(root), e.Name(), "state.json"))
		if err != nil || st.RunID != e.Name() {
			continue
		}
		out = append(out, st)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].CreatedAt < out[j].CreatedAt })
	return out
}

// Save は状態を原子的に保存する（一時ファイルに書いてから rename）。Mu を持って呼ぶ。
func (s *Store) Save() {
	s.State.UpdatedAt = Now()
	data, err := json.MarshalIndent(s.State, "", "  ")
	if err != nil {
		panic(fmt.Sprintf("状態を JSON にできません: %v", err))
	}
	// 推測できない名前の一時ファイルを、リンクをたどらずに排他作成してから置き換える
	if err := saferead.WriteIntoDir(s.Dir, "state.json", data, 0o600); err != nil {
		panic(fmt.Sprintf("状態を保存できません: %v", err))
	}
}

// Event はイベントログ（events.jsonl）へ 1 行追記する。
func (s *Store) Event(typ string, data map[string]any) {
	m := map[string]any{"at": Now(), "type": typ}
	for k, v := range data {
		m[k] = v
	}
	line, err := json.Marshal(m)
	if err != nil {
		return
	}
	f, err := os.OpenFile(filepath.Join(s.Dir, "events.jsonl"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.Write(append(line, '\n'))
}

var unsafeKeyRE = regexp.MustCompile(`[^A-Za-z0-9._#-]+`)

// SafeKey は実行キーをファイル名に使える形へ変換する。
func SafeKey(key string) string { return unsafeKeyRE.ReplaceAllString(key, "__") }

// StepDir はステップの作業ディレクトリ（ランタイムだけが書く）を作って返す。
func (s *Store) StepDir(key string) string {
	dir := filepath.Join(s.Dir, "steps", SafeKey(key))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		panic(fmt.Sprintf("%s を作れません: %v", dir, err))
	}
	return dir
}

// AddPending は判断待ちを追加して保存する。Mu を持って呼ぶ。
func (s *Store) AddPending(p Pending) {
	for _, x := range s.State.Pending {
		if x.Key == p.Key {
			return
		}
	}
	p.CreatedAt = Now()
	s.State.Pending = append(s.State.Pending, &p)
	s.Save()
}

// ResolvePendingKey は、--approve などに指定されたキーを判断待ちの実行キーへ解決する。
// 実行キーが正式。判断待ちが 1 件だけで、指定がそのステップ ID（権限追加の要求なら escalation も）と一致する場合は省略形として受け付ける。
func ResolvePendingKey(pending []*Pending, given string, kinds ...string) (string, error) {
	var cands []*Pending
	for _, p := range pending {
		if len(kinds) == 0 || containsStr(kinds, p.Kind) {
			cands = append(cands, p)
		}
	}
	for _, p := range cands {
		if p.Key == given {
			return p.Key, nil
		}
	}
	if len(cands) == 1 {
		p := cands[0]
		if (p.Kind == "escalation" && given == "escalation") || given == stepIDOfKey(p.Key) {
			return p.Key, nil
		}
	}
	keys := make([]string, 0, len(cands))
	for _, p := range cands {
		keys = append(keys, p.Key)
	}
	list := "（なし）"
	if len(keys) > 0 {
		list = fmt.Sprint(keys)
	}
	return "", fmt.Errorf("判断待ちのキー %q はありません（判断待ち: %s）", given, list)
}

func containsStr(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

var keyTailRE = regexp.MustCompile(`([A-Za-z][A-Za-z0-9_-]*)#\d+(?::[A-Za-z0-9_.-]+)?$`)

// stepIDOfKey は実行キー（`impl#1/approve#2` など）の末尾のステップ ID を返す。
func stepIDOfKey(key string) string {
	if m := keyTailRE.FindStringSubmatch(key); m != nil {
		return m[1]
	}
	return ""
}

// Decide は判断を記録する。Mu を持って呼ぶ。
func (s *Store) Decide(key, decision, comment string) {
	s.State.Decisions[key] = &Decision{Decision: decision, Comment: comment, DecidedAt: Now()}
	var rest []*Pending
	for _, p := range s.State.Pending {
		if p.Key != key {
			rest = append(rest, p)
		}
	}
	if rest == nil {
		rest = []*Pending{}
	}
	s.State.Pending = rest
	s.Save()
	s.Event("decision", map[string]any{"key": key, "decision": decision, "comment": comment})
}

// LockAnswers は実行ごとの回答のロック（<実行の状態ディレクトリ>/answers.lock の flock）を取り、外す関数を返す。
// `yesand run --answer` による回答の受け付けと、再開時の質問の取り下げを排他にする。
func LockAnswers(runDir string) (func(), error) {
	f, err := os.OpenFile(filepath.Join(runDir, "answers.lock"), os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, err
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
	}, nil
}
