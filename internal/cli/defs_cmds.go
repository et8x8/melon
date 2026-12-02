package cli

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/spf13/cobra"
	"go.yaml.in/yaml/v3"

	"github.com/et8x8/melon/internal/config"
	"github.com/et8x8/melon/internal/defs"
	"github.com/et8x8/melon/internal/html"
	"github.com/et8x8/melon/internal/state"
	"github.com/et8x8/melon/internal/validate"
	"github.com/et8x8/melon/internal/value"
	"github.com/et8x8/melon/templates"
)

func (a *App) initCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "init [<dir>]",
		Short: "運用定義ディレクトリの雛形（AGENTS.md・CLAUDE.md・config.yaml・サンプル定義）を生成する",
		Long:  "運用定義ディレクトリの雛形を生成する。<dir> を省略すると --dir ＞ YESAND_DIR ＞ カレントディレクトリに生成する。\nGit リポジトリでなくてもよい。既にあるファイルは上書きしない。",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			var dir string
			if len(args) == 1 {
				abs, err := filepath.Abs(args[0])
				if err != nil {
					return err
				}
				dir = abs
			} else {
				d, err := a.resolveDir()
				if err != nil {
					return err
				}
				dir = d
			}
			if _, err := os.Lstat(filepath.Join(dir, config.FileName)); err == nil {
				return usagef("%s には既に %s があります（初期化済み）", dir, config.FileName)
			}
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return err
			}
			var created, skipped []string
			err := fs.WalkDir(templates.Init, templates.InitRoot, func(p string, d fs.DirEntry, err error) error {
				if err != nil {
					return err
				}
				rel := strings.TrimPrefix(strings.TrimPrefix(p, templates.InitRoot), "/")
				if rel == "" {
					return nil
				}
				target := filepath.Join(dir, filepath.FromSlash(rel))
				if d.IsDir() {
					return os.MkdirAll(target, 0o755)
				}
				if _, err := os.Lstat(target); err == nil {
					skipped = append(skipped, rel)
					return nil
				}
				data, err := templates.Init.ReadFile(p)
				if err != nil {
					return err
				}
				f, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
				if err != nil {
					return err
				}
				if _, err := f.Write(data); err != nil {
					f.Close()
					return err
				}
				created = append(created, rel)
				return f.Close()
			})
			if err != nil {
				return err
			}
			fmt.Fprintf(a.Stdout, "運用定義ディレクトリを初期化しました: %s（%d ファイル）\n", dir, len(created))
			for _, s := range skipped {
				fmt.Fprintf(a.Stdout, "  既にあるため残しました: %s\n", s)
			}
			fmt.Fprintln(a.Stdout, "対象プロジェクトは Orca に登録された Git リポジトリから自動で取得します。yesand projects list で確認してください。")
			return nil
		},
	}
}

type catalogEntry struct {
	ID          any    `json:"id" yaml:"id"`
	Kind        any    `json:"kind" yaml:"kind"`
	Name        any    `json:"name,omitempty" yaml:"name,omitempty"`
	Description any    `json:"description,omitempty" yaml:"description,omitempty"`
	Tags        any    `json:"tags,omitempty" yaml:"tags,omitempty"`
	Inputs      any    `json:"inputs,omitempty" yaml:"inputs,omitempty"`
	Outputs     any    `json:"outputs,omitempty" yaml:"outputs,omitempty"`
	Path        string `json:"path" yaml:"path"`
	Error       string `json:"error,omitempty" yaml:"error,omitempty"`
}

func (a *App) catalogCommand() *cobra.Command {
	var kinds, tags []string
	var format string
	c := &cobra.Command{
		Use:   "catalog",
		Short: "workflows/・steps/・workers/・agents/ の先頭 YAML ヘッダだけを一覧出力する",
		Long:  "本体を読まずにヘッダだけを集めるため、AI が少ないコンテキストで全体を把握できる。",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := a.load()
			if err != nil {
				return err
			}
			defer c.close()
			want := defs.Kinds
			if len(kinds) > 0 {
				want = nil
				for _, k := range kinds {
					kk := defs.Kind(k)
					ok := false
					for _, x := range defs.Kinds {
						if x == kk {
							ok = true
						}
					}
					if !ok {
						return usagef("--kind が不正です: %s", k)
					}
					want = append(want, kk)
				}
			}
			var entries []catalogEntry
			for _, kind := range want {
				files, err := defs.ListFiles(c.root, kind)
				if err != nil {
					return err
				}
				for _, f := range files {
					data, err := defs.ReadFile(c.root, f, defs.MaxDefinitionBytes)
					var h map[string]any
					if err == nil {
						h, err = defs.ReadHeaderOnly(data, f)
					}
					if err != nil {
						entries = append(entries, catalogEntry{ID: filepath.Base(f), Kind: string(kind), Path: f, Error: err.Error()})
						continue
					}
					if len(tags) > 0 {
						have := map[string]bool{}
						for _, t := range value.Strings(h["tags"]) {
							have[t] = true
						}
						match := true
						for _, t := range tags {
							if !have[t] {
								match = false
							}
						}
						if !match {
							continue
						}
					}
					entries = append(entries, catalogEntry{ID: h["id"], Kind: h["kind"], Name: h["name"], Description: h["description"], Tags: h["tags"], Inputs: h["inputs"], Outputs: h["outputs"], Path: f})
				}
			}
			switch format {
			case "json":
				if entries == nil {
					entries = []catalogEntry{}
				}
				a.printJSON(entries)
			case "text":
				for _, e := range entries {
					var io []string
					if in := value.Strings(e.Inputs); len(in) > 0 {
						io = append(io, "in: "+strings.Join(in, ", "))
					}
					if out := value.Strings(e.Outputs); len(out) > 0 {
						io = append(io, "out: "+strings.Join(out, ", "))
					}
					desc := value.Stringify(e.Description)
					if e.Error != "" {
						desc = e.Error
					}
					line := fmt.Sprintf("%-8s %-24s %s", value.Stringify(e.Kind), value.Stringify(e.ID), desc)
					if len(io) > 0 {
						line += "  [" + strings.Join(io, " / ") + "]"
					}
					fmt.Fprintln(a.Stdout, line)
				}
			case "yaml":
				if len(entries) == 0 {
					fmt.Fprintln(a.Stdout, "[]")
					return nil
				}
				b, err := yaml.Marshal(entries)
				if err != nil {
					return err
				}
				fmt.Fprint(a.Stdout, string(b))
			default:
				return usagef("--format は text / json / yaml のいずれかです")
			}
			return nil
		},
	}
	c.Flags().StringSliceVar(&kinds, "kind", nil, "絞り込む種別（workflow / step / worker / agent、複数可）")
	c.Flags().StringSliceVar(&tags, "tag", nil, "すべて含むタグで絞り込む（複数可）")
	c.Flags().StringVar(&format, "format", "text", "出力形式（text / json / yaml）")
	return c
}

func (a *App) validateCommand() *cobra.Command {
	var asJSON bool
	c := &cobra.Command{
		Use:   "validate",
		Short: "schema_version と全定義ファイル（呼び出しルール・循環参照・セッション契約・並列制約）を検証する",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := a.load()
			if err != nil {
				return err
			}
			defer c.close()
			issues := validate.All(c.root, c.cfg)
			errs := validate.Errors(issues)
			if asJSON {
				if issues == nil {
					issues = []validate.Issue{}
				}
				a.printJSON(map[string]any{"ok": len(errs) == 0, "issues": issues})
			} else {
				if len(issues) > 0 {
					fmt.Fprintln(a.Stdout, validate.Format(issues))
				}
				if len(errs) == 0 {
					fmt.Fprintf(a.Stdout, "検証に成功しました（警告 %d 件）\n", len(issues))
				} else {
					fmt.Fprintf(a.Stdout, "検証に失敗しました（エラー %d 件、警告 %d 件）\n", len(errs), len(issues)-len(errs))
				}
			}
			if len(errs) > 0 {
				return exitCode(ExitUsage)
			}
			return nil
		},
	}
	c.Flags().BoolVar(&asJSON, "json", false, "JSON で出力する")
	return c
}

var flowIDRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

func (a *App) renderCommand() *cobra.Command {
	var kind, inputsFile, out string
	var inputs []string
	var depth int
	c := &cobra.Command{
		Use:   "render <workflow-id>",
		Short: "チャット確認用の縦フロー HTML を生成する",
		Long:  "ワークフロー（--kind step なら再利用ステップ）の構造・セッション・入力パラメータ・各ステップの遷移条件を縦に流れる HTML にする。\n--out を省略すると .state/html/<id>.html に書き出す。書き出したパスを標準出力に表示する。",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id := args[0]
			if !flowIDRE.MatchString(id) {
				return usagef("id が不正です: %s", id)
			}
			if kind != "workflow" && kind != "step" {
				return usagef("--kind は workflow か step です")
			}
			c, err := a.load()
			if err != nil {
				return err
			}
			defer c.close()
			repo, err := defs.OpenRepo(c.dir)
			if err != nil {
				return err
			}
			defer repo.Close()
			var f *defs.Flow
			if kind == "workflow" {
				f, err = repo.Workflow(id)
			} else {
				f, err = repo.Step(id)
			}
			if err != nil {
				var de *defs.Error
				if errors.As(err, &de) {
					return &UsageError{Msg: err.Error()}
				}
				return err
			}
			vals, err := a.inputs(inputsFile, inputs)
			if err != nil {
				return err
			}
			page := html.Render(repo, f, html.Options{InputValues: vals, ExpandDepth: depth})
			target := out
			if target == "" {
				target = filepath.Join(state.StateDir(c.dir), "html", id+".html")
			}
			target, err = filepath.Abs(target)
			if err != nil {
				return err
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			if err := os.WriteFile(target, []byte(page), 0o644); err != nil {
				return err
			}
			fmt.Fprintln(a.Stdout, target)
			return nil
		},
	}
	c.Flags().StringVar(&kind, "kind", "workflow", "workflow か step")
	c.Flags().StringArrayVar(&inputs, "input", nil, "入力パラメータ key=value（複数可）")
	c.Flags().StringVar(&inputsFile, "inputs-file", "", "入力パラメータの YAML / JSON ファイル")
	c.Flags().IntVar(&depth, "expand-depth", 2, "再利用ステップの中身を展開する深さ（0 で展開しない）")
	c.Flags().StringVar(&out, "out", "", "出力先の HTML ファイル")
	return c
}
