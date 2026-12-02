package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/et8x8/melon/internal/gitx"
	"github.com/et8x8/melon/internal/knowledge"
	"github.com/et8x8/melon/internal/lifecycle"
	"github.com/et8x8/melon/internal/orca"
	"github.com/et8x8/melon/internal/projects"
	"github.com/et8x8/melon/internal/state"
	"github.com/et8x8/melon/internal/value"
)

func (a *App) statusCommand() *cobra.Command {
	var asJSON, all bool
	c := &cobra.Command{
		Use:   "status [<run-id>]",
		Short: "実行状態・承認待ちを確認する",
		Long:  "引数なしで実行の一覧（既定は未完了のみ、--all で全件）、run-id 指定で詳細を表示する。",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := a.load()
			if err != nil {
				return err
			}
			defer c.close()
			if len(args) == 0 {
				var runs []*state.RunState
				for _, r := range state.List(c.dir) {
					if all || (r.Status != "succeeded" && r.Status != "failed") {
						runs = append(runs, r)
					}
				}
				if asJSON {
					out := []map[string]any{}
					for _, r := range runs {
						keys := []string{}
						for _, p := range r.Pending {
							keys = append(keys, p.Key)
						}
						out = append(out, map[string]any{"run_id": r.RunID, "workflow": r.WorkflowID, "status": r.Status, "active": r.Active, "pending": keys, "updated_at": r.UpdatedAt})
					}
					a.printJSON(out)
					return nil
				}
				if len(runs) == 0 {
					if all {
						fmt.Fprintln(a.Stdout, "実行履歴はありません")
					} else {
						fmt.Fprintln(a.Stdout, "未完了の実行はありません（--all で全件）")
					}
				}
				for _, r := range runs {
					extra := ""
					if len(r.Pending) > 0 {
						var keys []string
						for _, p := range r.Pending {
							keys = append(keys, p.Key)
						}
						extra = " 判断待ち: " + strings.Join(keys, ", ")
					} else if len(r.Active) > 0 {
						extra = " 実行中: " + strings.Join(r.Active, ", ")
					}
					fmt.Fprintf(a.Stdout, "%s  %-11s %s%s\n", r.RunID, r.Status, r.WorkflowID, extra)
				}
				return nil
			}
			store, err := state.Load(c.dir, args[0])
			if err != nil {
				return &UsageError{Msg: err.Error()}
			}
			s := store.State
			if asJSON {
				a.printJSON(s)
				return nil
			}
			lines := []string{
				"実行 ID     : " + s.RunID,
				"ワークフロー: " + s.WorkflowID,
				"状態        : " + s.Status,
				"worktree    : " + s.Worktree,
				"開始        : " + s.CreatedAt,
				"更新        : " + s.UpdatedAt,
			}
			if s.OrcaRunID != "" {
				lines = append(lines, "Orca Run    : "+s.OrcaRunID)
			}
			if s.Error != "" {
				lines = append(lines, "エラー      : "+s.Error)
			}
			lines = append(lines, "", "ステップ:")
			for _, k := range sortedJournalKeys(s) {
				e := s.Journal[k]
				st := "実行中"
				switch {
				case e.Status == "done" && e.Result != nil:
					st = e.Result.Status
				case e.PendingEscalation != 0:
					st = "権限承認待ち"
				}
				who := ""
				if e.Session != nil {
					name := e.Session.SessionName
					if name == "" {
						name = e.Session.WorkerID
					}
					who = " [" + name
					if e.Session.DispatchID != "" {
						who += " " + e.Session.DispatchID
					}
					who += "]"
				}
				lines = append(lines, fmt.Sprintf("  %-8s %s%s", st, e.Key, who))
			}
			if len(s.Sessions) > 0 {
				lines = append(lines, "", "セッション:")
				for _, name := range sortedSessionNames(s) {
					r := s.Sessions[name]
					st := "未起動"
					switch {
					case r.StartFresh:
						st = "次は新しい会話"
					case r.Live != nil && !r.Live.Closed:
						st = "起動中"
					case r.ConversationCLI != "":
						st = "停止中（再開できる会話あり）"
					}
					line := fmt.Sprintf("  %-16s %s  %s  実行 %d 回", r.Name, r.WorkerID, st, r.Turns)
					if r.LastRunAt != "" {
						line += "  最終 " + r.LastRunAt
					}
					if r.HandoverFile != "" {
						line += "  引き継ぎメモあり"
					}
					lines = append(lines, line)
				}
			}
			if s.ContinuedFrom != "" {
				lines = append(lines, "", "引き継ぎ元: "+s.ContinuedFrom)
			}
			if s.Closed {
				lines = append(lines, "", "片付け済み（yesand close）")
			}
			if len(s.Pending) > 0 {
				lines = append(lines, "", "判断待ち:")
				for _, p := range s.Pending {
					lines = append(lines, fmt.Sprintf("  [%s] %s: %s", p.Kind, p.Key, p.Message))
				}
			}
			if len(s.Outputs) > 0 {
				lines = append(lines, "", "戻り値: "+value.JSON(s.Outputs, false))
			}
			fmt.Fprintln(a.Stdout, strings.Join(lines, "\n"))
			return nil
		},
	}
	c.Flags().BoolVar(&asJSON, "json", false, "JSON で出力する")
	c.Flags().BoolVar(&all, "all", false, "終了済みの実行も表示する")
	return c
}

func sortedJournalKeys(s *state.RunState) []string {
	keys := make([]string, 0, len(s.Journal))
	for k := range s.Journal {
		keys = append(keys, k)
	}
	// 開始時刻の順に並べる
	for i := 1; i < len(keys); i++ {
		for j := i; j > 0 && s.Journal[keys[j]].StartedAt < s.Journal[keys[j-1]].StartedAt; j-- {
			keys[j], keys[j-1] = keys[j-1], keys[j]
		}
	}
	return keys
}

func sortedSessionNames(s *state.RunState) []string {
	keys := make([]string, 0, len(s.Sessions))
	for k := range s.Sessions {
		keys = append(keys, k)
	}
	for i := 1; i < len(keys); i++ {
		for j := i; j > 0 && keys[j] < keys[j-1]; j-- {
			keys[j], keys[j-1] = keys[j-1], keys[j]
		}
	}
	return keys
}

// checkClosable は片付けてよいチェーンか（実行中・停止未確認のものがないか）を確かめる。
func checkClosable(chain []*state.RunState) error {
	for _, r := range chain {
		if (r.Status == "running" && lifecycle.PIDAlive(r.PID)) || r.Status == "waiting" {
			return usagef("実行 %s が終了していません（%s）。終了してから片付けてください", r.RunID, r.Status)
		}
		var live []string
		for _, s := range r.Sessions {
			if s.Live != nil && !s.Live.Closed {
				live = append(live, s.Name)
			}
		}
		if len(live) > 0 {
			return usagef("実行 %s のセッション（%s）の停止を確認できていません。Orca でターミナルを閉じてから片付けてください", r.RunID, strings.Join(live, ", "))
		}
		if r.StopUnconfirmed {
			return usagef("実行 %s に停止を確認できなかったワーカーがあります。Orca でターミナルを閉じてから、状態ファイルの stopUnconfirmed を消して片付けてください", r.RunID)
		}
		if len(r.LaunchingTerminals) > 0 {
			return usagef("実行 %s に起動の途中で中断したワーカーのターミナルが残っている可能性があります。yesand run --resume で再開するか、Orca でターミナルを閉じてから状態ファイルの launchingTerminals を消してください", r.RunID)
		}
	}
	return nil
}

// worktreeOps は close が使う Orca の worktree 操作（テストで差し替える）。
type worktreeOps struct {
	identity func(path string) (instanceID, key string)
	remove   func(key string) error
}

func (a *App) closeCommand() *cobra.Command {
	var keep, dry bool
	c := &cobra.Command{
		Use:   "close <run-id>",
		Short: "worktree 同一性照合のうえ worktree とセッション状態を片付ける",
		Long: `実行と、--continue-from でつながった実行のチェーン全体を片付ける。
  - yesand が作った worktree は、作成時の Orca の識別子と一致することを確かめてから orca worktree rm（--force なし）で削除する
    （ブランチは残す。未コミットの変更があれば Orca が削除を断る）。照合できない・削除できない場合は、何も消さずに中止する
  - worktree を削除できたら（または削除しない場合）、名前付きセッションの状態を削除する`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			runID := args[0]
			if !state.ValidRunID(runID) {
				return usagef("不正な実行 ID です: %s", runID)
			}
			c, err := a.load()
			if err != nil {
				return err
			}
			defer c.close()
			chain, err := lifecycle.ChainOf(c.dir, runID)
			if err != nil {
				return &UsageError{Msg: err.Error()}
			}
			if err := checkClosable(chain); err != nil {
				return err
			}
			tip := chain[len(chain)-1]
			created := false
			for _, r := range chain {
				if r.WorktreeCreated {
					created = true
				}
			}
			_, statErr := os.Stat(tip.Worktree)
			removeWT := !keep && created && statErr == nil
			ids := func(ch []*state.RunState) []string {
				out := []string{}
				for _, r := range ch {
					out = append(out, r.RunID)
				}
				return out
			}
			if dry {
				var wt any
				if removeWT {
					wt = tip.Worktree
				}
				a.printJSON(map[string]any{"runs": ids(chain), "remove_session_dirs": nonNilStrings(lifecycle.SessionStateDirs(c.dir, chain)), "remove_worktree": wt})
				return nil
			}
			// チェーンのロックを取る。ロックを取ってからチェーンと状態を読み直して確かめ直す
			lock, err := lifecycle.LockChain(c.dir, runID)
			if err != nil {
				return &UsageError{Msg: err.Error()}
			}
			defer lock.Release()
			chain, err = lifecycle.ChainOf(c.dir, runID)
			if err != nil {
				return &UsageError{Msg: err.Error()}
			}
			if err := checkClosable(chain); err != nil {
				return err
			}
			if chain[len(chain)-1].RunID != tip.RunID {
				return usagef("実行 %s のチェーンが確認の後に変わりました。もう一度実行してください", runID)
			}
			if removeWT {
				ops := a.worktreeOps
				if ops == nil {
					client := orca.NewClient(c.cfg, "")
					ops = &worktreeOps{
						identity: func(p string) (string, string) { return orca.WorktreeIdentity(client, p) },
						remove:   func(k string) error { return orca.RemoveWorktree(client, k) },
					}
				}
				var expected *state.WorktreeIdentity
				for _, r := range chain {
					if r.WorktreeIdentity != nil {
						expected = r.WorktreeIdentity
						break
					}
				}
				var wtErr string
				if expected == nil {
					wtErr = "作成時の worktree の識別子が記録されていないため、同じ worktree か確かめられません"
				} else if cur, _ := ops.identity(tip.Worktree); cur == "" {
					wtErr = "そのパスの worktree の識別子を Orca から取得できません"
				} else if cur != expected.InstanceID {
					wtErr = fmt.Sprintf("そのパスの worktree は、この実行が作ったものではありません（識別子 %s）", cur)
				} else if err := ops.remove(expected.Key); err != nil {
					wtErr = err.Error()
				}
				if wtErr != "" {
					a.printJSON(map[string]any{"runs": ids(chain), "removed_session_dirs": []string{}, "worktree": map[string]any{"kept": tip.Worktree, "error": wtErr}})
					fmt.Fprintf(a.Stderr, "worktree %s を削除できなかったため、片付けを中止しました（セッションの状態も残しています）: %s\n"+
						"未コミットの変更などを確認してから片付け直してください。worktree を残してセッションの状態だけを片付ける場合は --keep-worktree を付けてください。\n", tip.Worktree, wtErr)
					return exitCode(ExitFailure)
				}
			}
			// 片付け済みとして記録してから、セッションの状態を削除する（削除の途中で継続実行・再開を受け付けない）
			for _, r := range chain {
				s, err := state.Load(c.dir, r.RunID)
				if err != nil {
					return err
				}
				s.Mu.Lock()
				s.State.Closed = true
				s.Save()
				s.Mu.Unlock()
			}
			dirs := lifecycle.SessionStateDirs(c.dir, chain)
			base, err := filepath.EvalSymlinks(state.RunsDir(c.dir))
			if err != nil {
				return err
			}
			for _, d := range dirs {
				if !strings.HasPrefix(d, base+string(filepath.Separator)) {
					return fmt.Errorf("%s は .state/runs/ の外です", d)
				}
				if err := os.RemoveAll(d); err != nil {
					return err
				}
			}
			var wt any
			if removeWT {
				wt = map[string]any{"removed": tip.Worktree}
			}
			a.printJSON(map[string]any{"runs": ids(chain), "removed_session_dirs": nonNilStrings(dirs), "worktree": wt})
			return nil
		},
	}
	c.Flags().BoolVar(&keep, "keep-worktree", false, "worktree は削除せず、セッションの状態だけを片付ける")
	c.Flags().BoolVar(&dry, "dry-run", false, "削除するものを表示するだけ")
	return c
}

func nonNilStrings(l []string) []string {
	if l == nil {
		return []string{}
	}
	return l
}

// projectListItem は yesand projects list --json の 1 件。
type projectListItem struct {
	projects.Repo
	Summary      string `json:"summary"`
	UpdatedAt    string `json:"updated_at"`
	IndexedHead  string `json:"indexed_head"`
	CurrentHead  string `json:"current_head"`
	NeedsRefresh bool   `json:"needs_refresh"`
	Stale        bool   `json:"stale"`
	StaleReason  string `json:"stale_reason"`
	// RefreshToken は要約の作成を始める時点の状態。要約を保存するとき yesand projects update --token に渡す。
	RefreshToken string `json:"refresh_token"`
}

func (a *App) projectsCommand() *cobra.Command {
	c := &cobra.Command{Use: "projects", Short: "対象プロジェクト（Orca に登録された Git リポジトリ）と要約インデックスの参照・更新"}
	var asJSON, staleOnly bool
	list := &cobra.Command{
		Use:   "list [--json] [--stale-only]",
		Short: "Orca の Git リポジトリを、要約インデックスの要約・鮮度と合わせて一覧する",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := a.load()
			if err != nil {
				return err
			}
			defer c.close()
			repos, err := projects.ListRepos(orca.NewClient(c.cfg, ""))
			if err != nil {
				return err
			}
			ttl := time.Duration(c.cfg.Projects.IndexTTLHours) * time.Hour
			now := time.Now()
			items := []projectListItem{}
			for _, r := range projects.External(c.dir, repos) {
				e, lerr := projects.LoadEntry(c.dir, r.ID)
				it := projectListItem{Repo: r, CurrentHead: projects.Head(r.Path)}
				if e != nil {
					it.Summary, it.UpdatedAt, it.IndexedHead, it.NeedsRefresh = e.Summary, e.UpdatedAt, e.IndexedHead, e.NeedsRefresh
				}
				it.RefreshToken = projects.CurrentToken(e, it.CurrentHead).String()
				it.StaleReason = projects.Staleness(e, lerr, ttl, it.CurrentHead, now)
				it.Stale = it.StaleReason != ""
				if staleOnly && !it.Stale {
					continue
				}
				items = append(items, it)
			}
			if asJSON {
				a.printJSON(items)
				return nil
			}
			if len(items) == 0 {
				if staleOnly {
					fmt.Fprintln(a.Stdout, "要約の更新が必要なプロジェクトはありません")
				} else {
					fmt.Fprintln(a.Stdout, "Orca に Git リポジトリが登録されていません（Orca でリポジトリを追加してください）")
				}
			}
			for _, it := range items {
				label := "最新"
				if it.Stale {
					label = "要更新: " + it.StaleReason
				}
				key := it.CanonicalKey
				if key == "" {
					key = "-"
				}
				d := projects.Display
				fmt.Fprintf(a.Stdout, "%s  [%s]  %s  %s  (id %s)\n", d(it.DisplayName), label, d(key), d(it.Path), d(it.ID))
				if it.Summary != "" {
					first, _, _ := strings.Cut(it.Summary, "\n")
					fmt.Fprintf(a.Stdout, "    %s\n", d(first))
				}
			}
			return nil
		},
	}
	list.Flags().BoolVar(&asJSON, "json", false, "JSON で出力する")
	list.Flags().BoolVar(&staleOnly, "stale-only", false, "要約の更新が必要なプロジェクトだけを出力する")
	var summary, summaryFile, token string
	update := &cobra.Command{
		Use:   "update <project> (--summary <text> | --summary-file <path>) [--token <refresh_token>]",
		Short: "対象プロジェクトの要約を要約インデックスに保存する（project は Orca の ID・canonicalKey・displayName）",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			spec := args[0]
			if spec == projects.ControlID {
				return usagef("%q は運用定義ディレクトリ自身を表す予約 ID で、要約インデックスの対象ではありません", projects.ControlID)
			}
			if (summary == "") == (summaryFile == "") {
				return usagef("--summary か --summary-file のどちらか一方を指定してください")
			}
			text := summary
			if summaryFile != "" {
				b, err := readLimited(summaryFile, projects.MaxSummaryBytes)
				if err != nil {
					return usagef("%s を読めません: %v", summaryFile, err)
				}
				text = string(b)
			}
			text = strings.TrimSpace(text)
			if text == "" {
				return usagef("要約が空です")
			}
			if len(text) > projects.MaxSummaryBytes {
				return usagef("要約は %d バイト以下にしてください", projects.MaxSummaryBytes)
			}
			var since *projects.Token
			if token != "" {
				t, err := projects.ParseToken(token)
				if err != nil {
					return usagef("%v", err)
				}
				since = &t
			}
			c, err := a.load()
			if err != nil {
				return err
			}
			defer c.close()
			repos, err := projects.ListRepos(orca.NewClient(c.cfg, ""))
			if err != nil {
				return err
			}
			r, err := projects.Resolve(c.dir, repos, spec)
			if err != nil {
				return &UsageError{Msg: err.Error()}
			}
			// HEAD はインデックスのロックを取った後に読む
			e, rejected, err := projects.UpdateSummary(c.dir, r, text, since, func() string { return projects.Head(r.Path) }, time.Now())
			if err != nil {
				return err
			}
			if rejected != "" {
				why := "要約の作成を始めた後に、新しい更新の印が付いたか、別の要約が保存されています"
				if rejected == projects.RejectHead {
					why = "要約の作成を始めた後に、対象リポジトリの HEAD が変わっています"
				}
				fmt.Fprintf(a.Stderr, "要約を保存しませんでした: %s (id %s)。%s。yesand projects list --json で refresh_token を取り直し、内容を確かめてから要約を作り直してください。\n", projects.Display(e.DisplayName), projects.Display(r.ID), why)
				return exitCode(ExitFailure)
			}
			fmt.Fprintf(a.Stdout, "要約を更新しました: %s (id %s, HEAD %s)\n", projects.Display(e.DisplayName), projects.Display(e.RepoID), shortSHA(e.IndexedHead))
			return nil
		},
	}
	update.Flags().StringVar(&summary, "summary", "", "要約の本文")
	update.Flags().StringVar(&summaryFile, "summary-file", "", "要約の本文を書いたファイル")
	update.Flags().StringVar(&token, "token", "", "要約の作成を始める前に yesand projects list --json で得た refresh_token（作成中に付いた更新の印を消さないため）")
	c.AddCommand(list, update)
	return c
}

// readLimited はファイルを上限まで読む（上限を超えたらエラー）。
func readLimited(path string, limit int) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	if err != nil {
		return nil, err
	}
	if len(b) > limit {
		return nil, fmt.Errorf("%d バイトを超えています", limit)
	}
	return b, nil
}

func shortSHA(s string) string {
	if s == "" {
		return "不明"
	}
	if len(s) > 12 {
		return s[:12]
	}
	return s
}

func (a *App) knowledgeCommand() *cobra.Command {
	c := &cobra.Command{Use: "knowledge", Short: "生の学び（knowledge/raw/）の件数確認・追加"}
	var asJSON bool
	status := &cobra.Command{
		Use:   "status",
		Short: "生の学びの件数とキュレーションの閾値を表示する",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := a.load()
			if err != nil {
				return err
			}
			defer c.close()
			n := len(knowledge.ListRaw(c.dir))
			th := c.cfg.Knowledge.CurateThreshold
			if asJSON {
				a.printJSON(map[string]any{"raw": n, "threshold": th, "should_curate": n >= th})
				return nil
			}
			fmt.Fprintf(a.Stdout, "生の学び: %d 件（キュレーションの閾値 %d 件）\n", n, th)
			if n >= th {
				fmt.Fprintln(a.Stdout, "閾値を超えています。yesand run curate-knowledge で整理してください。")
			}
			return nil
		},
	}
	status.Flags().BoolVar(&asJSON, "json", false, "JSON で出力する")
	var bodyFile string
	add := &cobra.Command{
		Use:   "add --body-file <file>",
		Short: "生の学びを 1 件追加する（司令塔が対話中に得た学びなど）",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if bodyFile == "" {
				return usagef("--body-file を指定してください")
			}
			c, err := a.load()
			if err != nil {
				return err
			}
			defer c.close()
			b, err := os.ReadFile(bodyFile)
			if err != nil {
				return err
			}
			if strings.TrimSpace(string(b)) == "" {
				return usagef("%s が空です", bodyFile)
			}
			f, err := knowledge.Record(c.dir, knowledge.Meta{Source: "commander"}, string(b))
			if err != nil {
				return err
			}
			fmt.Fprintln(a.Stdout, f)
			return nil
		},
	}
	add.Flags().StringVar(&bodyFile, "body-file", "", "学びの本文（Markdown）のファイル")
	c.AddCommand(status, add)
	return c
}

func (a *App) internalCommand() *cobra.Command {
	c := &cobra.Command{Use: "internal", Short: "ワークフローの command ステップから呼ぶ内部ヘルパー", Hidden: true}
	var out, wt string
	snap := &cobra.Command{
		Use:   "snapshot --out FILE [--worktree PATH]",
		Short: "ディレクトリの全ファイル（.git を除く）の署名を保存する（検証候補の署名に使う）",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if out == "" {
				return usagef("--out を指定してください")
			}
			dir, err := filepath.Abs(wt)
			if err != nil {
				return err
			}
			s := gitx.SnapshotFiles(dir)
			b, err := json.Marshal(s)
			if err != nil {
				return err
			}
			if err := os.MkdirAll(filepath.Dir(out), 0o700); err != nil {
				return err
			}
			if err := os.WriteFile(out, b, 0o600); err != nil {
				return err
			}
			fmt.Fprintf(a.Stdout, "%d 件\n", len(s))
			return nil
		},
	}
	snap.Flags().StringVar(&out, "out", "", "署名の保存先")
	snap.Flags().StringVar(&wt, "worktree", ".", "署名を取るディレクトリ")
	var o struct{ worktree, scratch, commit, parent, candidate, expect string }
	imp := &cobra.Command{
		Use:   "import-commit --scratch DIR --commit OID --parent OID --candidate DIR --expect-snapshot FILE [--worktree PATH]",
		Short: "サンドボックス内で作ったコミットを検証して取り込む",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if o.scratch == "" || o.commit == "" || o.parent == "" || o.candidate == "" || o.expect == "" {
				return usagef("--scratch・--commit・--parent・--candidate・--expect-snapshot を指定してください")
			}
			b, err := os.ReadFile(o.expect)
			if err != nil {
				return err
			}
			var snap map[string]string
			if err := json.Unmarshal(b, &snap); err != nil {
				return usagef("%s は yesand internal snapshot の出力ではありません", o.expect)
			}
			abs := func(p string) string { r, _ := filepath.Abs(p); return r }
			commit, errs := gitx.ImportCommit(gitx.ImportOptions{Worktree: abs(o.worktree), Scratch: abs(o.scratch), Commit: o.commit, Parent: o.parent, Candidate: abs(o.candidate), ExpectSnapshot: snap})
			if len(errs) > 0 {
				var lines []string
				for _, e := range errs {
					lines = append(lines, "- "+e)
				}
				fmt.Fprintf(a.Stderr, "コミットを取り込みませんでした:\n%s\n", strings.Join(lines, "\n"))
				return exitCode(ExitFailure)
			}
			fmt.Fprintln(a.Stdout, commit)
			return nil
		},
	}
	f := imp.Flags()
	f.StringVar(&o.worktree, "worktree", ".", "取り込み先の worktree")
	f.StringVar(&o.scratch, "scratch", "", "作業用リポジトリ")
	f.StringVar(&o.commit, "commit", "", "取り込むコミット")
	f.StringVar(&o.parent, "parent", "", "コミット作成前の HEAD")
	f.StringVar(&o.candidate, "candidate", "", "検証候補のディレクトリ")
	f.StringVar(&o.expect, "expect-snapshot", "", "検証候補の署名（yesand internal snapshot の出力）")
	c.AddCommand(snap, imp)
	return c
}
