// Package launch は、ワーカー起動計画（nono プロファイル・PATH shim・CLI 引数・合成プロンプト）と、
// command ステップのサンドボックス設定を組み立てる。
package launch

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"

	"github.com/et8x8/melon/internal/config"
	"github.com/et8x8/melon/internal/defs"
	"github.com/et8x8/melon/internal/expr"
	"github.com/et8x8/melon/internal/gitx"
	"github.com/et8x8/melon/internal/saferead"
	"github.com/et8x8/melon/internal/state"
)

// Error は起動計画を作れないことを表す。
type Error struct{ Msg string }

func (e *Error) Error() string { return e.Msg }

func errorf(format string, a ...any) error { return &Error{Msg: fmt.Sprintf(format, a...)} }

// Plan はワーカーの起動計画。
type Plan struct {
	WorkerID   string
	CLI        string
	CLICommand string
	Resumed    bool
	Model      string
	Effort     string
	Warnings   []string
	Worktree   string
	OutputDir  string
	// OutputPrefix は出力ファイル名の接頭辞。
	OutputPrefix string
	// Spec は Orca へ渡すタスク本文（合成プロンプト + タスク + 実行プロトコル）。
	Spec string
	// ProfilePath は書き出した nono プロファイル（nono.enabled: false のときは空）。
	ProfilePath string
	Profile     map[string]any
	ShimDir     string
	// Env はサンドボックス起動時に追加する環境変数（PATH 以外）。
	Env map[string]string
	// Argv は起動する argv。先頭は nono コマンドの絶対パス（nono.enabled: false のときは CLI の絶対パス）。
	Argv []string
	// ShellCommand は Orca ターミナルで実行するシェルコマンド文字列。
	ShellCommand string
	// WritesWorktree はワーカーが worktree（またはその一部）へ書き込めるか（追加権限も含めた実効の権限）。
	WritesWorktree bool
}

// writesWorktree は nono プロファイルの書き込み許可が worktree（またはその一部・親）を含むかを返す。
func writesWorktree(profile map[string]any, worktree string) bool {
	if wd, _ := profile["workdir"].(map[string]any); wd["access"] == "readwrite" {
		return true
	}
	// 継承するプロファイル（nono_extends）の許可は確かめられないので、書き込めるものとして扱う
	if _, ok := profile["extends"]; ok {
		return true
	}
	fs, _ := profile["filesystem"].(map[string]any)
	wt := realpathOr(worktree)
	sep := string(filepath.Separator)
	for _, k := range []string{"allow", "allow_file"} {
		list, _ := fs[k].([]string)
		for _, p := range list {
			rp := realpathOr(p)
			if rp == wt || strings.HasPrefix(rp, wt+sep) || strings.HasPrefix(wt, strings.TrimSuffix(rp, sep)+sep) {
				return true
			}
		}
	}
	return false
}

// Input は起動計画の入力。
type Input struct {
	// NoOutputs は戻り値を読まないターン（compact の引き継ぎメモなど）。
	NoOutputs bool
	// ControlDir は運用定義ディレクトリ（${CONTROL_REPO}）。
	ControlDir string
	// Repo は定義スナップショット（prompts を読む）。
	Repo   *defs.Repo
	Config *config.Config
	// Worker は候補を 1 つに決めたワーカー。
	Worker     *defs.Worker
	TaskPrompt string
	Model      string
	Effort     string
	Worktree   string
	// OutputDir はワーカーが書き込める出力ディレクトリ。親ディレクトリはワーカーが書き込めない場所にすること。
	OutputDir    string
	OutputPrefix string
	// WorkDir は生成物（nono プロファイル・shim・CLI の隔離設定）を置くディレクトリ。
	WorkDir string
	// RunStateDir は実行ごとの状態ディレクトリ（${RUN_STATE_DIR}）。
	RunStateDir string
	// ProtectedDir はワーカーに書き込ませないディレクトリ（運用定義ディレクトリの .state。実行の状態・定義スナップショットを含む）。
	// その配下の個別のディレクトリ（出力先・キャッシュ）への書き込みは許可するが、ここ自体やその親への書き込みは許可しない。
	ProtectedDir       string
	ExtraPermissions   *state.ExtraPermissions
	ResumeConversation bool
	CLISessionID       string
	// Environ はテンプレート変数に使う環境変数（既定は os.Environ）。
	Environ []string
}

var varRE = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)(?::-((?:[^{}]|\{[^{}]*\})*))?\}`)

// ExpandPathTemplate は `${VAR}` / `${VAR:-既定値}` / `~` を展開する。未定義（既定値なし）なら ok が偽。
func ExpandPathTemplate(t string, vars map[string]string) (string, bool) {
	missing := false
	var once func(s string) string
	once = func(s string) string {
		return varRE.ReplaceAllStringFunc(s, func(m string) string {
			sm := varRE.FindStringSubmatch(m)
			if v := vars[sm[1]]; v != "" {
				return v
			}
			if strings.Contains(m, ":-") {
				return once(sm[2])
			}
			missing = true
			return ""
		})
	}
	out := once(t)
	if missing {
		return "", false
	}
	if out == "~" || strings.HasPrefix(out, "~/") {
		out = filepath.Join(vars["HOME"], out[1:])
	}
	return out, true
}

// ExpandPaths はパステンプレートの配列を展開する。未定義変数を含むもの・相対パスは警告して除外する。
func ExpandPaths(list []string, vars map[string]string, label string, warnings *[]string) []string {
	var out []string
	for _, t := range list {
		v, ok := ExpandPathTemplate(t, vars)
		if !ok {
			*warnings = append(*warnings, fmt.Sprintf("%s の %q は未定義の変数を含むため除外しました", label, t))
			continue
		}
		if !filepath.IsAbs(v) {
			*warnings = append(*warnings, fmt.Sprintf("%s の %q が絶対パスにならないため除外しました（%s）", label, t, v))
			continue
		}
		out = append(out, filepath.Clean(v))
	}
	return out
}

func envMap(environ []string) map[string]string {
	m := map[string]string{}
	for _, kv := range environ {
		if i := strings.IndexByte(kv, '='); i > 0 {
			m[kv[:i]] = kv[i+1:]
		}
	}
	return m
}

// realpathOr は p の実パスを返す。p がなければ、存在する親までさかのぼって実パスにし、残りをつなぐ。
func realpathOr(p string) string {
	abs, _ := filepath.Abs(p)
	rest := ""
	for cur := abs; ; cur = filepath.Dir(cur) {
		if r := saferead.RealDir(cur); r != "" {
			return filepath.Join(r, rest)
		}
		if filepath.Dir(cur) == cur {
			return abs
		}
		rest = filepath.Join(filepath.Base(cur), rest)
	}
}

// reservedRunEntries は実行の状態ディレクトリの中で、ランタイムが管理する場所（ワーカー・コマンドの定義からは書き込みを許可しない）。
var reservedRunEntries = []string{"state.json", "events.jsonl", "definition-snapshot", "steps", "sessions", "orca-receipts", "answers"}

// CheckProtected は、定義や追加権限に由来する書き込み許可が、yesand の状態ディレクトリ（protected。運用定義ディレクトリの .state）を
// 書き換えられるものでないかを確かめる。.state の中で許可するのは、今の実行の状態ディレクトリ（runDir）の配下のうち、
// ランタイムが管理する場所（状態ファイル・定義スナップショット・ステップとセッションの作業領域など）を除いた場所（キャッシュなど）だけ。
func CheckProtected(write []string, protected, runDir string) error {
	if protected == "" {
		return nil
	}
	pr := realpathOr(protected)
	rd := ""
	if runDir != "" {
		rd = realpathOr(runDir)
	}
	sep := string(filepath.Separator)
	within := func(p, base string) bool { return p == base || strings.HasPrefix(p, strings.TrimSuffix(base, sep)+sep) }
	for _, p := range write {
		rp := realpathOr(p)
		if within(pr, rp) {
			return errorf("書き込み許可 %s は yesand の状態ディレクトリ %s を含むため許可できません（運用定義ディレクトリを worktree にする場合は、書き込み先を knowledge/ などに限ってください）", p, protected)
		}
		if !within(rp, pr) {
			continue
		}
		ok := rd != "" && rp != rd && within(rp, rd)
		if ok {
			// 実行の状態ディレクトリ直下の最初の名前で判定する（state.json の一時ファイルなど、管理領域で始まる名前も拒否する）
			first := strings.SplitN(strings.TrimPrefix(rp, strings.TrimSuffix(rd, sep)+sep), sep, 2)[0]
			for _, r := range reservedRunEntries {
				if first == r || strings.HasPrefix(first, r+".") || strings.HasPrefix(first, ".") {
					ok = false
				}
			}
		}
		if !ok {
			return errorf("書き込み許可 %s は yesand が管理する状態ディレクトリの中を指すため許可できません（使えるのは、この実行の状態ディレクトリの中のキャッシュなどの場所だけです）", p)
		}
	}
	return nil
}

// NonoProfileInput は nono プロファイルの入力。
type NonoProfileInput struct {
	Name, Description    string
	Read, Write, Domains []string
	Credentials, Extends []string
	Worktree             string
	// Workdir は nono の --workdir（プロセスの起動ディレクトリ。空なら Worktree）。workdir.access はここへの書き込み可否で決める。
	Workdir  string
	Warnings *[]string
}

func uniq(list []string) []string { return defs.Union(list) }

// BuildNonoProfile は nono のプロファイルを組み立てる。
// 書き込み許可は読み書き（allow）、それ以外は読み取り専用（read）にし、単一ファイルは *_file 項目へ振り分ける。
// 存在しないパスは警告して除外する。通信先がなければ通信を完全に遮断する。
func BuildNonoProfile(o NonoProfileInput) map[string]any {
	kind := func(p string) string {
		st, err := os.Stat(p)
		if err != nil {
			return "none"
		}
		if st.Mode().IsRegular() {
			return "file"
		}
		return "dir"
	}
	write := uniq(o.Write)
	worktreeWritable := false
	for _, w := range write {
		if w == o.Worktree {
			worktreeWritable = true
		}
	}
	if !worktreeWritable {
		// worktree を書き込み不可にしたいのに、その親ディレクトリへの書き込みを許可すると意味がなくなるため除外する
		realWt := realpathOr(o.Worktree)
		var kept []string
		for _, p := range write {
			rp := realpathOr(p)
			prefix := rp
			if !strings.HasSuffix(prefix, string(filepath.Separator)) {
				prefix += string(filepath.Separator)
			}
			if realWt == rp || strings.HasPrefix(realWt, prefix) {
				*o.Warnings = append(*o.Warnings, fmt.Sprintf("書き込み許可 %s は worktree を含むため除外しました（worktree は読み取り専用）", p))
				continue
			}
			kept = append(kept, p)
		}
		write = kept
	}
	inWrite := map[string]bool{}
	for _, w := range write {
		inWrite[w] = true
	}
	var read []string
	for _, r := range uniq(o.Read) {
		if !inWrite[r] {
			read = append(read, r)
		}
	}
	existing := func(list []string) []string {
		var out []string
		for _, p := range list {
			if kind(p) != "none" {
				out = append(out, p)
				continue
			}
			*o.Warnings = append(*o.Warnings, fmt.Sprintf("存在しないパス %s はサンドボックスの許可から除外しました", p))
		}
		return out
	}
	r, w := existing(read), existing(write)
	pick := func(list []string, k string) []string {
		out := []string{}
		for _, p := range list {
			if kind(p) == k {
				out = append(out, p)
			}
		}
		return out
	}
	network := map[string]any{}
	domains := uniq(o.Domains)
	if len(domains) == 0 {
		network["block"] = true
	} else {
		network["allow_domain"] = domains
		if len(o.Credentials) > 0 {
			network["credentials"] = o.Credentials
		}
	}
	// 継承元の通信プロファイル（network_profile）で許可が広がらないよう、明示的に消す
	network["network_profile"] = nil
	access := "read"
	workdir := o.Workdir
	if workdir == "" {
		workdir = o.Worktree
	}
	if workdir == o.Worktree {
		if worktreeWritable {
			access = "readwrite"
		}
	} else {
		for _, p := range write {
			if p == workdir {
				access = "readwrite"
			}
		}
	}
	profile := map[string]any{
		"meta":    map[string]any{"name": o.Name, "description": o.Description},
		"workdir": map[string]any{"access": access},
		"filesystem": map[string]any{
			"read":       pick(r, "dir"),
			"read_file":  pick(r, "file"),
			"allow":      pick(w, "dir"),
			"allow_file": pick(w, "file"),
		},
		"network": network,
	}
	ext := uniq(o.Extends)
	if len(ext) == 1 {
		profile["extends"] = ext[0]
	} else if len(ext) > 1 {
		profile["extends"] = ext
	}
	return profile
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o600)
}

// safeEnvKeys はサンドボックス内のコマンドへ渡してよい変数（名前で列挙する。接頭辞で広く許可すると、
// GOPROXY の認証情報のように値に秘密を含む変数まで渡してしまうため。GOPROXY は値に認証情報を含み得るので渡さない）。
var safeEnvKeys = map[string]bool{
	"PATH": true, "HOME": true, "USER": true, "LOGNAME": true, "SHELL": true, "LANG": true, "TERM": true, "TMPDIR": true, "TZ": true,
	"GOROOT": true, "GOPATH": true, "GOCACHE": true, "GOMODCACHE": true, "GOFLAGS": true, "GOOS": true, "GOARCH": true,
	"GOAMD64": true, "GOARM64": true, "GOTOOLCHAIN": true, "GOEXPERIMENT": true, "GOPRIVATE": true, "GONOPROXY": true,
	"GONOSUMDB": true, "GONOSUMCHECK": true, "GOSUMDB": true, "GOTELEMETRY": true, "CGO_ENABLED": true,
}
var safeEnvPrefixes = []string{"LC_"}
var secretEnvRE = regexp.MustCompile(`(?i)(TOKEN|SECRET|PASSWORD|PASSWD|CREDENTIAL|API_?KEY|PRIVATE|AUTH)`)

// MinimalEnv は、環境変数のうちサンドボックス内のコマンドへ渡してよいもの（秘密情報や Orca のトークンは渡さない）。
func MinimalEnv(environ []string) map[string]string {
	out := map[string]string{}
	for k, v := range envMap(environ) {
		if secretEnvRE.MatchString(k) {
			continue
		}
		ok := safeEnvKeys[k]
		for _, p := range safeEnvPrefixes {
			if strings.HasPrefix(k, p) {
				ok = true
			}
		}
		// URL に認証情報（user:pass@）を含み得る値は渡さない
		if ok && !(strings.Contains(v, "@") && strings.Contains(v, "://")) {
			out[k] = v
		}
	}
	return out
}

// CommandSandbox は command ステップのサンドボックス実行の設定。
type CommandSandbox struct {
	// Prefix は nono run の argv 接頭辞（末尾は --）。nono.enabled: false のときは空。
	Prefix      []string
	ProfilePath string
	Env         map[string]string
}

// BuildCommandSandbox は command ステップを nono のサンドボックス内で実行するための argv 接頭辞を作る。
// 既定は worktree の読み書きと Git のディレクトリの読み取りだけを許可し、通信は遮断する。
// cwd はコマンドの作業ディレクトリ（nono の --workdir にも使う。nono は --workdir でプロセスを起動する）。
func BuildCommandSandbox(cfg *config.Config, spec defs.CommandSandbox, worktree, cwd, workDir string, warnings *[]string, stepEnv map[string]string, createUnder, protected string, environ []string) (*CommandSandbox, error) {
	vars := envMap(environ)
	for k, v := range stepEnv {
		// nono は NONO_ で始まる環境変数（NONO_ALLOW など）からも権限を読むため、ステップの env では渡させない
		if strings.HasPrefix(k, "NONO_") {
			return nil, errorf("サンドボックス付き command の env に %q は使えません（NONO_ で始まる変数は nono の設定として読まれます）", k)
		}
		vars[k] = v
	}
	vars["WORKTREE"] = worktree
	tmp := filepath.Join(workDir, "tmp")
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		return nil, err
	}
	wa := spec.WriteAllow
	if !spec.WriteAllowSet {
		wa = []string{"${WORKTREE}"}
	}
	writes := ExpandPaths(wa, vars, "sandbox.write_allow", warnings)
	if err := CheckProtected(writes, protected, createUnder); err != nil {
		return nil, err
	}
	// 実行の状態ディレクトリ配下の書き込み先（キャッシュなど）は作っておく
	if createUnder != "" {
		for _, w := range writes {
			if strings.HasPrefix(w, createUnder+string(filepath.Separator)) {
				_ = os.MkdirAll(w, 0o700)
			}
		}
	}
	// nono.enabled: false のときは nono でラップしない（最小限の環境変数・一時ディレクトリ・実行後の .git 検査は呼び出し側で維持する）
	if !cfg.NonoEnabled() {
		return &CommandSandbox{Env: map[string]string{"TMPDIR": tmp}}, nil
	}
	nono, err := ResolveExecutable(cfg.Nono.Command, environ)
	if err != nil {
		return nil, err
	}
	profile := BuildNonoProfile(NonoProfileInput{
		Name:        "command-step",
		Description: "command ステップ用に yesand が生成",
		Read:        append(ExpandPaths(spec.ReadAllow, vars, "sandbox.read_allow", warnings), gitx.GitDirsFor(worktree)...),
		Write:       append(writes, tmp),
		Domains:     spec.NetworkAllowDomains,
		Extends:     spec.NonoExtends,
		Worktree:    worktree,
		Workdir:     cwd,
		Warnings:    warnings,
	})
	pp := filepath.Join(workDir, "nono-profile.json")
	if err := writeJSON(pp, profile); err != nil {
		return nil, err
	}
	// --silent: nono の表示を標準出力に混ぜない（command の出力を値として使うため）
	// --allow-cwd: 作業ディレクトリ（--workdir）の許可を確認なしで与える（権限はプロファイルの workdir.access に従う。
	// 付けないと、非対話では起動を拒否し、端末では確認待ちで止まる）
	prefix := append([]string{nono, "run", "--silent", "--allow-cwd", "--profile", pp, "--workdir", cwd}, cfg.Nono.ExtraArgs...)
	prefix = append(prefix, "--")
	return &CommandSandbox{Prefix: prefix, ProfilePath: pp, Env: map[string]string{"TMPDIR": tmp}}, nil
}

// ComposePrompts は prompts 配列を指定順に連結する（空行区切り）。ファイルは定義スナップショットの中から読む。
func ComposePrompts(repo *defs.Repo, w *defs.Worker) (string, error) {
	var parts []string
	for _, p := range w.Prompts {
		if p.IsInline {
			parts = append(parts, p.Inline)
			continue
		}
		text, err := repo.ReadPrompt(p.File)
		if err != nil {
			return "", errorf("prompts のファイル %q を読めません: %v", p.File, err)
		}
		parts = append(parts, strings.TrimRight(text, " \t\r\n"))
	}
	return strings.Join(parts, "\n\n"), nil
}

func describeOutputs(w *defs.Worker) string {
	keys := w.OutputKeys()
	if len(keys) == 0 {
		return "（このワーカーに戻り値の定義はありません。output.json は省略できます）"
	}
	var lines []string
	for _, k := range keys {
		o := w.Outputs[k]
		req := "必須"
		if !o.IsRequired() {
			req = "任意"
		}
		t := o.Type
		if t == "" {
			t = "string"
		}
		lines = append(lines, fmt.Sprintf("  - %s (%s, %s): %s", k, t, req, o.Description))
	}
	return strings.Join(lines, "\n")
}

// OutputFileNames は出力ファイルの名前（接頭辞付き）。
type OutputFileNames struct{ Output, Learnings string }

// FileNames は出力ファイル名を返す。
func FileNames(prefix string) OutputFileNames {
	return OutputFileNames{Output: prefix + "output.json", Learnings: prefix + "learnings.md"}
}

// ProtocolSection はタスク末尾に付ける実行プロトコル。
func ProtocolSection(w *defs.Worker, worktree, outputDir, prefix string, noOutputs bool) string {
	n := FileNames(prefix)
	lines := []string{"## 実行プロトコル（ランタイムが自動付与）", "- 作業ディレクトリ: " + worktree}
	if noOutputs {
		lines = append(lines, "- 戻り値: このタスクでは戻り値（output.json）は書かないでください。タスクに書かれたファイルだけを書き出してください。")
	} else {
		lines = append(lines, fmt.Sprintf("- 戻り値: 作業を終える前に、次のキーを持つ JSON オブジェクトを %s に書き出してください。", filepath.Join(outputDir, n.Output)), describeOutputs(w))
	}
	lines = append(lines,
		fmt.Sprintf("- 学びの記録: 再現性があり非自明な学び（環境特有の罠、プロジェクト固有の規約、不足していた権限など）があれば %s に Markdown で追記してください。", filepath.Join(outputDir, n.Learnings)),
		"- 完了報告: 戻り値（ある場合）を書き出してから、Orca の指示（このタスクの前後に Orca が付けた手順）に従って `orca orchestration send --type worker_done --outcome succeeded`（失敗なら `failed`）を送り、ターンを終えてください。"+
			"本文（--body）には結果の要約を書いてください。worker_done を送った時点で完了として扱われます。",
		"- 質問: 仮定を置いても進められない点があるときだけ、`orca orchestration ask --question \"<質問>\"` を送り、ターンを終えて待ってください。回答は Orca がメッセージとして届けます。",
		"- 権限不足: サンドボックスに拒否されたパスや通信先が作業に必要な場合は、"+
			"`orca orchestration send --type escalation --subject 権限追加の要求 --body '{\"read\": [...], \"write\": [...], \"domains\": [...], \"reason\": \"...\"}'` を送り（本文は JSON にしてください）、作業を中断してターンを終えてください（worker_done は送りません）。"+
			"承認されると、同じ worktree のまま権限を追加して再開します。",
		"- ほかのワーカーやターミナルの操作（`orca terminal`・`orca worktree`・`worker-start` など）は行わないでください。Orca との通信は上の報告・質問・要求だけにしてください。",
	)
	if deny := w.CommandPolicy.DenyCommands; len(deny) > 0 {
		lines = append(lines, "- 禁止コマンド: "+strings.Join(deny, " / ")+"（実行するとブロックされます）")
	}
	if w.AllowedDiff != nil {
		allowed := *w.AllowedDiff
		v := "（なし。ファイルを変更してはいけません）"
		if len(allowed) > 0 {
			v = strings.Join(allowed, ", ")
		}
		lines = append(lines, "- 変更してよいパス: "+v+"。範囲外の変更は完了時に検出され失敗になります。")
	}
	return strings.Join(lines, "\n")
}

// OrcaSockets は Orca の orca-runtime.json（runtimeFile）から、kind が unix の transports の endpoint（制御ソケット）を読む。
// ソケットのファイル名は Orca の起動ごとに変わるため、ワーカーの起動のたびに読む。
// 許可するのは実在するソケットだけ（--allow-unix-socket はそのパスの読み取りも許可するため、通常のファイルは許可しない）。
func OrcaSockets(runtimeFile string) ([]string, error) {
	// ノンブロッキングで開き（FIFO などで止まらない）、リンクをたどらず、通常のファイルと大きさの上限を確かめて読む
	data, err := saferead.ReadBytes(filepath.Dir(runtimeFile), filepath.Base(runtimeFile), 1024*1024, "")
	if err != nil {
		return nil, errorf("%s", saferead.Describe("Orca の "+runtimeFile, err))
	}
	var rt struct {
		Transports []struct {
			Kind     string `json:"kind"`
			Endpoint string `json:"endpoint"`
		} `json:"transports"`
	}
	if err := json.Unmarshal(data, &rt); err != nil {
		return nil, errorf("Orca の %s の形式が不正です: %v", runtimeFile, err)
	}
	var out []string
	for _, t := range rt.Transports {
		if t.Kind != "unix" {
			continue
		}
		p := t.Endpoint
		if !filepath.IsAbs(p) || filepath.Clean(p) != p {
			return nil, errorf("Orca の %s にある unix ソケットのパス %q が絶対パスではありません", runtimeFile, p)
		}
		st, err := os.Stat(p)
		if err != nil || st.Mode()&os.ModeSocket == 0 {
			return nil, errorf("Orca の %s にある %s が unix ソケットではありません", runtimeFile, p)
		}
		out = append(out, p)
	}
	if len(out) == 0 {
		return nil, errorf("Orca の %s に unix ソケットがありません（Orca が起動しているか確認してください）", runtimeFile)
	}
	return uniq(out), nil
}

// ResolveExecutable はコマンド名を、ランタイムの PATH から絶対パスに解決する。
func ResolveExecutable(cmd string, environ []string) (string, error) {
	if strings.Contains(cmd, "/") {
		abs, err := filepath.Abs(cmd)
		if err != nil {
			return "", err
		}
		return abs, nil
	}
	for _, d := range filepath.SplitList(envMap(environ)["PATH"]) {
		if !filepath.IsAbs(d) {
			continue
		}
		p := filepath.Join(d, cmd)
		if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() && st.Mode().Perm()&0o111 != 0 {
			return p, nil
		}
	}
	return "", errorf("コマンド %q を PATH から絶対パスに解決できません", cmd)
}

// CommandExists はコマンドが実行できるか。
func CommandExists(cmd string, environ []string) bool {
	_, err := ResolveExecutable(cmd, environ)
	if err != nil {
		return false
	}
	if strings.Contains(cmd, "/") {
		st, err := os.Stat(cmd)
		return err == nil && st.Mode().IsRegular() && st.Mode().Perm()&0o111 != 0
	}
	return true
}

// workerPassEnv はワーカーの起動時に Orca ターミナルの環境から引き継ぐ変数（これ以外は CLI ごとの pass_env で明示する）。
var workerPassEnv = []string{"HOME", "USER", "LOGNAME", "SHELL", "TERM", "COLORTERM", "TERM_PROGRAM", "LANG", "LC_ALL", "LC_CTYPE", "TZ", "TMPDIR"}

var envNameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
var sessionIDRE = regexp.MustCompile(`^[A-Za-z0-9-]{1,128}$`)

// trustWorkspace は、ランタイムが作った隔離ディレクトリの設定ファイルで、worktree を信頼済みにする。
func trustWorkspace(format, dir, name, worktree string) error {
	text, err := saferead.ReadFile(dir, name, 16*1024*1024, "")
	if err != nil {
		text = ""
	}
	if format == "claude-json" {
		doc := map[string]any{}
		if strings.TrimSpace(text) != "" {
			var v any
			if json.Unmarshal([]byte(text), &v) == nil {
				if m, ok := v.(map[string]any); ok {
					doc = m
				}
			}
		}
		projects, _ := doc["projects"].(map[string]any)
		if projects == nil {
			projects = map[string]any{}
		}
		p, _ := projects[worktree].(map[string]any)
		if p == nil {
			p = map[string]any{}
		}
		p["hasTrustDialogAccepted"] = true
		projects[worktree] = p
		doc["projects"] = projects
		b, err := json.MarshalIndent(doc, "", "  ")
		if err != nil {
			return err
		}
		return saferead.WriteIntoDir(dir, name, b, 0o600)
	}
	q, _ := json.Marshal(worktree)
	line := fmt.Sprintf("[projects.%s]\ntrust_level = \"trusted\"\n", q)
	if strings.Contains(text, line) {
		return nil
	}
	return saferead.WriteIntoDir(dir, name, []byte(text+"\n"+line), 0o600)
}

// RemoveCopiedCredentials は起動用ディレクトリの CLI の隔離設定ディレクトリから、ランタイムが複製したファイル（認証情報など）だけを削除する。
// 会話の履歴は、完了後の継続実行で再開するために残す。
func RemoveCopiedCredentials(cfg *config.Config, launchDirs []string) {
	for _, ld := range launchDirs {
		for cli, a := range cfg.CLIs {
			iso := a.IsolatedConfig
			if iso == nil {
				continue
			}
			for _, c := range iso.Copy {
				env := c.Env
				if env == "" && len(iso.Env) > 0 {
					env = iso.Env[0]
				}
				if env == "" || !saferead.IsPlainName(c.To) {
					continue
				}
				saferead.RemoveEntry(filepath.Join(ld, "cli-config", cli, env, c.To))
			}
		}
	}
}

// BuildAttachPlan は、中断前に起動済みだったワーカーへ再接続する（完了待ちだけを行う）ための計画。
// タスク本文だけを作り、サンドボックス設定・shim・隔離設定ディレクトリは作り直さない。
func BuildAttachPlan(in Input) *Plan {
	w := in.Worker
	cli := w.Agent.Inline.CLI
	cmd := cli
	if a := in.Config.CLIs[cli]; a != nil {
		cmd = a.Command
	}
	spec := "## 今回のタスク\n" + in.TaskPrompt + "\n\n---\n\n" + ProtocolSection(w, in.Worktree, in.OutputDir, in.OutputPrefix, in.NoOutputs)
	return &Plan{WorkerID: w.ID(), CLI: cli, CLICommand: cmd, Worktree: in.Worktree, OutputDir: in.OutputDir, OutputPrefix: in.OutputPrefix, Spec: spec, Env: map[string]string{}}
}

// BuildPlan はワーカーの起動計画を作る（nono プロファイル・shim・隔離設定ディレクトリを書き出す）。
func BuildPlan(in Input) (*Plan, error) {
	w := in.Worker
	cli := w.Agent.Inline.CLI
	a := in.Config.CLIs[cli]
	if a == nil {
		return nil, errorf("agent.cli %q のアダプタが config.yaml にありません", cli)
	}
	environ := in.Environ
	if environ == nil {
		environ = os.Environ()
	}
	var warnings []string

	// model / effort の検証（非対応の effort は警告して無視、厳格モードではエラー）
	model := in.Model
	if model == "" {
		model = w.Agent.Inline.Model
	}
	effort := in.Effort
	if effort == "" {
		effort = w.Agent.Inline.Effort
	}
	if effort != "" {
		if reason := a.EffortSupport(model, effort); reason != "" {
			warnings = append(warnings, fmt.Sprintf("effort %q を無視します: %s", effort, reason))
			effort = ""
		}
	}
	if model != "" && len(a.ModelArgs) == 0 {
		warnings = append(warnings, fmt.Sprintf("CLI %q は model 指定に非対応のため、model %q を無視します", cli, model))
	}

	for _, d := range []string{in.WorkDir, in.OutputDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return nil, err
		}
	}
	vars := envMap(environ)
	vars["WORKTREE"] = in.Worktree
	vars["OUTPUT_DIR"] = in.OutputDir
	vars["CONTROL_REPO"] = in.ControlDir
	vars["RUN_STATE_DIR"] = in.RunStateDir
	expand := func(list []string, label string) []string { return ExpandPaths(list, vars, label, &warnings) }
	sb := w.Sandbox
	extra := in.ExtraPermissions
	if extra == nil {
		extra = &state.ExtraPermissions{}
	}

	// CLI の設定ディレクトリの隔離（ユーザー本来の設定ディレクトリには書き込ませない）
	cliEnv := map[string]string{}
	var isolatedDirs []string
	if iso := a.IsolatedConfig; iso != nil {
		// 隔離ディレクトリはワーカーが書き込める。既にある場合（権限追加後の再起動・会話の再開）は、
		// 実ディレクトリであることを確かめ、ランタイムが置くファイルはリンクをたどらない方法で置き換える
		cc := filepath.Join(in.WorkDir, "cli-config")
		if err := os.MkdirAll(cc, 0o700); err != nil {
			return nil, err
		}
		base := filepath.Join(cc, cli)
		fresh := false
		if err := os.Mkdir(base, 0o700); err == nil {
			fresh = true
		} else if !errors.Is(err, os.ErrExist) {
			return nil, err
		}
		if !saferead.IsRealDir(base) {
			return nil, errorf("%s が実ディレクトリではありません", base)
		}
		for _, name := range iso.Env {
			if !envNameRE.MatchString(name) {
				return nil, errorf("clis.%s.isolated_config.env の変数名 %q は使えません", cli, name)
			}
			dir := filepath.Join(base, name)
			if fresh {
				if err := os.Mkdir(dir, 0o700); err != nil {
					return nil, err
				}
			} else if !saferead.IsRealDir(dir) {
				if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
					if err := os.Mkdir(dir, 0o700); err != nil {
						return nil, err
					}
				} else {
					return nil, errorf("隔離設定ディレクトリ %s が実ディレクトリではありません（シンボリックリンクなど）", dir)
				}
			}
			cliEnv[name] = dir
			isolatedDirs = append(isolatedDirs, dir)
		}
		// 認証情報などの複製は起動のたびに行う（実行の終了時に削除するため）。複製先はディレクトリ直下だけ
		for _, c := range iso.Copy {
			env := c.Env
			if env == "" && len(iso.Env) > 0 {
				env = iso.Env[0]
			}
			dir := cliEnv[env]
			if !saferead.IsPlainName(c.To) {
				return nil, errorf("isolated_config.copy の複製先 %q は隔離ディレクトリ直下のファイル名にしてください", c.To)
			}
			from, ok := ExpandPathTemplate(c.From, vars)
			if dir == "" || !ok {
				continue
			}
			st, err := os.Stat(from)
			if err != nil || !st.Mode().IsRegular() {
				continue
			}
			data, err := os.ReadFile(from)
			if err != nil {
				continue
			}
			if err := saferead.WriteIntoDir(dir, c.To, data, 0o600); err != nil {
				return nil, err
			}
		}
		if t := iso.TrustWorkspace; t != nil {
			env := t.Env
			if env == "" && len(iso.Env) > 0 {
				env = iso.Env[0]
			}
			if dir := cliEnv[env]; dir != "" {
				if !saferead.IsPlainName(t.File) {
					return nil, errorf("trust_workspace.file %q は隔離ディレクトリ直下のファイル名にしてください", t.File)
				}
				if err := trustWorkspace(t.Format, dir, t.File, in.Worktree); err != nil {
					return nil, err
				}
			}
		}
	}
	// 実行ごとの状態ディレクトリ配下の書き込み先（キャッシュなど）は作っておく
	if in.RunStateDir != "" {
		var tmpWarn []string
		for _, p := range ExpandPaths(sb.WriteAllow, vars, "sandbox.write_allow", &tmpWarn) {
			if strings.HasPrefix(p, in.RunStateDir+string(filepath.Separator)) {
				_ = os.MkdirAll(p, 0o700)
			}
		}
	}
	readList := uniq(concat(
		expand(sb.ReadAllow, "sandbox.read_allow"),
		expand(a.ReadPaths, "clis."+cli+".read_paths"),
		expand(extra.Read, "追加権限(read)"),
		// orca CLI（完了報告・質問・権限追加の要求に使う）
		expand(in.Config.OrcaSandboxReadPaths(), "orca.sandbox_read_paths."+runtime.GOOS),
		gitx.GitDirsFor(in.Worktree),
	))
	writeList := uniq(concat(
		expand(sb.WriteAllow, "sandbox.write_allow"),
		expand(a.WritePaths, "clis."+cli+".write_paths"),
		expand(extra.Write, "追加権限(write)"),
		isolatedDirs,
		[]string{in.OutputDir},
	))
	// 定義と追加権限に由来する書き込み許可を確かめる（出力先と CLI の隔離設定はランタイムが用意する場所なので対象外）
	if err := CheckProtected(concat(expand(sb.WriteAllow, "sandbox.write_allow"), expand(a.WritePaths, "clis."+cli+".write_paths"), expand(extra.Write, "追加権限(write)")), in.ProtectedDir, in.RunStateDir); err != nil {
		return nil, err
	}
	// 禁止コマンドの shim（プロファイルで読み取りを許可するため先に生成する）
	shimDir := filepath.Join(in.WorkDir, "shims")
	shims, err := BuildShims(w.CommandPolicy.DenyCommands, shimDir)
	if err != nil {
		return nil, err
	}
	domains := uniq(concat(sb.NetworkAllowDomains, a.NetworkDomains, extra.Domains))
	var creds []string
	if sb.SecretsProxy {
		creds = a.Credentials
	}
	profile := BuildNonoProfile(NonoProfileInput{
		Name:        "worker-" + w.ID(),
		Description: w.ID() + " 用に yesand が生成",
		Read:        append(readList, shimDir),
		Write:       writeList,
		Domains:     domains,
		Credentials: creds,
		Extends:     concat(a.NonoExtends, sb.NonoExtends),
		Worktree:    in.Worktree,
		Warnings:    &warnings,
	})
	nonoOn := in.Config.NonoEnabled()
	pp := ""
	if nonoOn {
		pp = filepath.Join(in.WorkDir, "nono-profile.json")
		if err := writeJSON(pp, profile); err != nil {
			return nil, err
		}
	} else if sb.SecretsProxy {
		warnings = append(warnings, "nono.enabled が false のため、sandbox.secrets_proxy（nono のファントムトークン）は使えません")
	}

	workerEnv := map[string]string{}
	for _, k := range sortedKeys(sb.Env) {
		v := sb.Env[k]
		if !envNameRE.MatchString(k) || k == "PATH" || strings.HasPrefix(k, "NONO_") {
			return nil, errorf("sandbox.env の変数名 %q は使えません", k)
		}
		x, ok := ExpandPathTemplate(v, vars)
		if !ok {
			warnings = append(warnings, fmt.Sprintf("sandbox.env.%s は未定義の変数を含むため渡しません", k))
			continue
		}
		workerEnv[k] = x
	}
	env := map[string]string{}
	for k, v := range shims.Env {
		env[k] = v
	}
	for k, v := range workerEnv {
		env[k] = v
	}
	for k, v := range cliEnv {
		env[k] = v
	}
	env["AGENT_SHIM_LOG"] = filepath.Join(in.OutputDir, "blocked-commands.log")

	// CLI 引数
	cliArgs := append([]string(nil), a.Args...)
	if model != "" {
		for _, s := range a.ModelArgs {
			cliArgs = append(cliArgs, strings.ReplaceAll(s, "{model}", model))
		}
	}
	if effort != "" {
		for _, s := range a.EffortArgs {
			cliArgs = append(cliArgs, strings.ReplaceAll(s, "{effort}", effort))
		}
	}
	sid := in.CLISessionID
	if sid != "" && !sessionIDRE.MatchString(sid) {
		return nil, errorf("会話の ID %q が不正です", sid)
	}
	resumed := false
	if in.ResumeConversation && len(a.ResumeArgs) > 0 {
		if a.ResumeNeedsID() && sid == "" {
			return nil, errorf("CLI %q の会話を再開するには会話の ID が必要です", cli)
		}
		for _, s := range a.ResumeArgs {
			cliArgs = append(cliArgs, strings.ReplaceAll(s, "{session_id}", sid))
		}
		resumed = true
	} else if sid != "" {
		for _, s := range a.SessionIDArgs {
			cliArgs = append(cliArgs, strings.ReplaceAll(s, "{session_id}", sid))
		}
	}

	var argv []string
	if nonoOn {
		// サンドボックスの外で起動する nono は、Orca ターミナルの PATH ではなく、ランタイムが解決した絶対パスで起動する
		nono, err := ResolveExecutable(in.Config.Nono.Command, environ)
		if err != nil {
			return nil, err
		}
		// --allow-cwd: worktree（--workdir）の許可を確認なしで与える（権限はプロファイルの workdir.access に従う。
		// 付けないと、端末では確認待ちで止まり、非対話では起動を拒否する）
		argv = []string{nono, "run", "--allow-cwd", "--profile", pp, "--workdir", in.Worktree}
		// Orca の制御ソケットへの接続は、orca-runtime.json に記されたソケットだけを個別に許可する
		// （ディレクトリ単位の許可は、Linux の Landlock では配下の再帰的な読み取り許可になり、Orca の鍵ファイルまで読めてしまう）
		if rf := in.Config.Orca.RuntimeFile; rf == "" {
			warnings = append(warnings, "orca.runtime_file が未指定のため、ワーカーは Orca の制御ソケットに接続できません（完了報告・質問が届きません）")
		} else {
			p, ok := ExpandPathTemplate(rf, vars)
			if !ok || !filepath.IsAbs(p) {
				return nil, errorf("orca.runtime_file %q を絶対パスに展開できません", rf)
			}
			socks, err := OrcaSockets(p)
			if err != nil {
				return nil, err
			}
			for _, s := range socks {
				argv = append(argv, "--allow-unix-socket", s)
			}
		}
		argv = append(argv, in.Config.Nono.ExtraArgs...)
		argv = append(argv, "--", a.Command)
	} else {
		// nono でラップしない。CLI も Orca ターミナルの PATH ではなく、ランタイムが解決した絶対パスで起動する
		// （環境変数の絞り込み・PATH shim・allowed_diff_paths の検査はそのまま効く）
		// 見つからないときは名前のまま渡す（起動側が CLI の有無を確かめ、なければ次の候補へ切り替える）
		cliPath, err := ResolveExecutable(a.Command, environ)
		if err != nil {
			cliPath = a.Command
		}
		argv = []string{cliPath}
	}
	argv = append(argv, cliArgs...)

	// Orca ターミナルの環境（利用者のシェルの環境変数。トークンなどを含み得る）はそのまま渡さず、
	// 決まった変数と、CLI ごとに許可した変数だけを引き継ぐ。${VAR+"VAR=$VAR"} は、変数が定義されているときだけ展開される
	passNames := uniq(concat(workerPassEnv, in.Config.Orca.WorkerPassEnv, a.PassEnv))
	for _, n := range passNames {
		if !envNameRE.MatchString(n) || n == "PATH" {
			return nil, errorf("orca.worker_pass_env または clis.%s.pass_env の変数名 %q は使えません", cli, n)
		}
	}
	parts := []string{
		// exec で起動し、CLI（nono）が終了したらターミナルごと終わるようにする。
		// ホストのシェルに戻ると、ランタイムがワーカーへ送る入力がサンドボックスの外のシェルに届いてしまうため
		"cd " + expr.ShellQuote(in.Worktree) + " &&",
		"exec /usr/bin/env -i",
	}
	for _, n := range passNames {
		parts = append(parts, fmt.Sprintf(`${%s+"%s=$%s"}`, n, n, n))
	}
	parts = append(parts, "PATH="+expr.ShellQuote(shimDir)+`:"$PATH"`)
	for _, k := range sortedKeys(env) {
		parts = append(parts, k+"="+expr.ShellQuote(env[k]))
	}
	for _, s := range argv {
		parts = append(parts, expr.ShellQuote(s))
	}

	composed, err := ComposePrompts(in.Repo, w)
	if err != nil {
		return nil, err
	}
	var specParts []string
	if composed != "" {
		specParts = append(specParts, composed)
	}
	specParts = append(specParts, "## 今回のタスク\n"+in.TaskPrompt, ProtocolSection(w, in.Worktree, in.OutputDir, in.OutputPrefix, in.NoOutputs))

	return &Plan{
		WorkerID: w.ID(), CLI: cli, CLICommand: a.Command, Resumed: resumed, Model: model, Effort: effort,
		Warnings: warnings, Worktree: in.Worktree, OutputDir: in.OutputDir, OutputPrefix: in.OutputPrefix,
		Spec: strings.Join(specParts, "\n\n---\n\n"), ProfilePath: pp, Profile: profile, ShimDir: shimDir,
		Env: env, Argv: argv, ShellCommand: strings.Join(parts, " "), WritesWorktree: !nonoOn || writesWorktree(profile, in.Worktree),
	}, nil
}

func concat(lists ...[]string) []string {
	var out []string
	for _, l := range lists {
		out = append(out, l...)
	}
	return out
}

func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
