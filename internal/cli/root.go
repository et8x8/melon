// Package cli は yesand のサブコマンド（spf13/cobra）を定義する。
package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/et8x8/melon/internal/config"
	"github.com/et8x8/melon/internal/defs"
	"github.com/et8x8/melon/internal/validate"
)

// 終了コード。
const (
	ExitOK      = 0
	ExitFailure = 1
	ExitUsage   = 2
	ExitWaiting = 3
)

// UsageError は使い方・定義の誤り（終了コード 2）。
type UsageError struct{ Msg string }

func (e *UsageError) Error() string { return e.Msg }

func usagef(format string, a ...any) error { return &UsageError{Msg: fmt.Sprintf(format, a...)} }

// exitCode はコマンドが返す終了コード（エラーなしで 0 以外を返すとき）。
type exitCode int

func (e exitCode) Error() string { return fmt.Sprintf("終了コード %d", int(e)) }

// App はコマンドの実行環境。
type App struct {
	Stdout io.Writer
	Stderr io.Writer
	Stdin  io.Reader
	// Getenv は環境変数を読む。
	Getenv func(string) string
	// Environ はワーカー・コマンドの起動に使う環境変数。
	Environ []string
	// Getwd はカレントディレクトリを返す。
	Getwd func() (string, error)
	// Executable は実行中の yesand のパス。
	Executable func() (string, error)
	dirFlag    string
	// newExecutor はワーカー実行器を作る（テストで差し替える）。
	newExecutor executorFactory
	// newWorktree は Orca の worktree を作る（テストで差し替える）。
	newWorktree worktreeFactory
	// worktreeOps は close が使う Orca の worktree 操作（テストで差し替える）。
	worktreeOps *worktreeOps
}

// NewApp は標準の入出力と環境変数を使う App を返す。
func NewApp() *App {
	return &App{Stdout: os.Stdout, Stderr: os.Stderr, Stdin: os.Stdin, Getenv: os.Getenv, Environ: os.Environ(), Getwd: os.Getwd, Executable: os.Executable}
}

// Execute はコマンドを実行し、終了コードを返す。
func (a *App) Execute(args []string) int {
	root := a.rootCommand()
	root.SetArgs(args)
	root.SetOut(a.Stdout)
	root.SetErr(a.Stderr)
	err := root.Execute()
	if err == nil {
		return ExitOK
	}
	var ec exitCode
	if errors.As(err, &ec) {
		return int(ec)
	}
	fmt.Fprintf(a.Stderr, "エラー: %v\n", err)
	var ue *UsageError
	if errors.As(err, &ue) {
		return ExitUsage
	}
	// cobra の未知のサブコマンド
	if strings.HasPrefix(err.Error(), "unknown command") {
		return ExitUsage
	}
	return ExitFailure
}

func (a *App) rootCommand() *cobra.Command {
	root := &cobra.Command{
		Use:           "yesand",
		Short:         "Orca ベースの AI エージェント駆動開発ツール",
		Long:          "yesand は、運用定義ディレクトリ（workflows/・steps/・workers/・agents/・prompts/・config.yaml）に従って、Orca 上のワーカーでワークフローを実行する。\n運用定義ディレクトリは --dir ＞ 環境変数 YESAND_DIR ＞ カレントディレクトリの順で決まる。",
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.PersistentFlags().StringVar(&a.dirFlag, "dir", "", "運用定義ディレクトリ（既定は環境変数 YESAND_DIR、なければカレントディレクトリ）")
	root.CompletionOptions.DisableDefaultCmd = true
	root.AddCommand(a.initCommand(), a.catalogCommand(), a.validateCommand(), a.renderCommand(), a.runCommand(),
		a.statusCommand(), a.closeCommand(), a.projectsCommand(), a.knowledgeCommand(), a.internalCommand())
	// フラグ・引数の誤りは、使い方の誤り（終了コード 2）として扱う
	var wrap func(c *cobra.Command)
	wrap = func(c *cobra.Command) {
		c.SetFlagErrorFunc(func(_ *cobra.Command, err error) error { return &UsageError{Msg: err.Error()} })
		if args := c.Args; args != nil {
			c.Args = func(cmd *cobra.Command, a []string) error {
				if err := args(cmd, a); err != nil {
					return &UsageError{Msg: err.Error()}
				}
				return nil
			}
		}
		for _, ch := range c.Commands() {
			wrap(ch)
		}
	}
	wrap(root)
	return root
}

// resolveDir は運用定義ディレクトリを決める（--dir ＞ YESAND_DIR ＞ カレントディレクトリ）。
func (a *App) resolveDir() (string, error) {
	d := a.dirFlag
	if d == "" {
		d = a.Getenv("YESAND_DIR")
	}
	if d == "" {
		wd, err := a.Getwd()
		if err != nil {
			return "", err
		}
		d = wd
	}
	abs, err := filepath.Abs(d)
	if err != nil {
		return "", err
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		abs = real
	}
	return abs, nil
}

// ctx は運用定義ディレクトリと設定。
type ctx struct {
	dir  string
	root *os.Root
	cfg  *config.Config
}

func (c *ctx) close() { c.root.Close() }

// openDir は運用定義ディレクトリを開く（config.yaml は読まない）。
func (a *App) openDir() (string, *os.Root, error) {
	dir, err := a.resolveDir()
	if err != nil {
		return "", nil, err
	}
	st, err := os.Stat(dir)
	if err != nil || !st.IsDir() {
		return "", nil, usagef("運用定義ディレクトリ %s がありません", dir)
	}
	r, err := os.OpenRoot(dir)
	if err != nil {
		return "", nil, err
	}
	return dir, r, nil
}

// load は運用定義ディレクトリを開き、config.yaml（schema_version）を読む。
func (a *App) load() (*ctx, error) {
	dir, err := a.resolveDir()
	if err != nil {
		return nil, err
	}
	st, err := os.Stat(dir)
	if err != nil || !st.IsDir() {
		return nil, usagef("運用定義ディレクトリ %s がありません", dir)
	}
	r, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	cfg, err := config.Load(r)
	if err != nil {
		r.Close()
		return nil, &UsageError{Msg: err.Error()}
	}
	return &ctx{dir: dir, root: r, cfg: cfg}, nil
}

// assertValid は定義を検査し、エラーがあれば中止する（警告は表示だけ）。
func (a *App) assertValid(root *os.Root, cfg *config.Config, label string) error {
	issues := validate.All(root, cfg)
	if w := validate.Warnings(issues); len(w) > 0 {
		fmt.Fprintln(a.Stderr, validate.Format(w))
	}
	if e := validate.Errors(issues); len(e) > 0 {
		fmt.Fprintln(a.Stderr, validate.Format(e))
		return usagef("%sにエラーが %d 件あります（yesand validate で確認できます）", label, len(e))
	}
	return nil
}

func (a *App) printJSON(v any) {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		fmt.Fprintln(a.Stdout, "{}")
		return
	}
	fmt.Fprintln(a.Stdout, string(b))
}

// parseKeyValues は `key=value` 形式の配列をマップにする。
func parseKeyValues(list []string, flag string) (map[string]any, error) {
	out := map[string]any{}
	for _, item := range list {
		i := strings.IndexByte(item, '=')
		if i <= 0 {
			return nil, usagef("%s は key=value の形式で指定してください（%s）", flag, item)
		}
		out[item[:i]] = item[i+1:]
	}
	return out, nil
}

// readInputsFile は入力名をキーとする YAML / JSON ファイルを読む。
func readInputsFile(file string) (map[string]any, error) {
	if file == "" {
		return map[string]any{}, nil
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	v, err := defs.ParseYAML(data)
	if err != nil {
		return nil, usagef("%s: %v", file, err)
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, usagef("%s は入力名をキーとするマッピングにしてください", file)
	}
	return m, nil
}

func (a *App) inputs(file string, list []string) (map[string]any, error) {
	m, err := readInputsFile(file)
	if err != nil {
		return nil, err
	}
	kv, err := parseKeyValues(list, "--input")
	if err != nil {
		return nil, err
	}
	for k, v := range kv {
		m[k] = v
	}
	return m, nil
}
