package cli

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/et8x8/melon/internal/config"
	"github.com/et8x8/melon/internal/defs"
	"github.com/et8x8/melon/internal/engine"
	"github.com/et8x8/melon/internal/expr"
	"github.com/et8x8/melon/internal/gitx"
	"github.com/et8x8/melon/internal/knowledge"
	"github.com/et8x8/melon/internal/launch"
	"github.com/et8x8/melon/internal/lifecycle"
	"github.com/et8x8/melon/internal/orca"
	"github.com/et8x8/melon/internal/projects"
	"github.com/et8x8/melon/internal/snapshot"
	"github.com/et8x8/melon/internal/state"
	"github.com/et8x8/melon/internal/value"
)

// executorFactory はワーカー実行器を作る。
type executorFactory func(cfg *config.Config, store *state.Store, environ []string) engine.WorkerExecutor

// worktreeFactory は Orca の worktree を作り、パスと識別子を返す（テストで差し替える）。
type worktreeFactory func(cfg *config.Config, repoPath, name, base, comment string) (string, *state.WorktreeIdentity, error)

func defaultExecutor(cfg *config.Config, store *state.Store, environ []string) engine.WorkerExecutor {
	return orca.NewExecutor(cfg, store, environ)
}

func defaultWorktree(cfg *config.Config, repoPath, name, base, comment string) (string, *state.WorktreeIdentity, error) {
	c := orca.NewClient(cfg, "")
	wt, err := orca.CreateWorktree(c, repoPath, name, base, comment)
	if err != nil {
		return "", nil, err
	}
	// 片付けのときに同じ worktree かを照合できるよう、Orca の識別子を記録する
	id, key := orca.WorktreeIdentity(c, wt)
	if id == "" {
		// 片付けで同じ worktree かを照合できないので、この worktree では実行しない
		return "", nil, fmt.Errorf("作成した worktree %s の識別子を Orca から取得できないため、実行を中止しました", wt)
	}
	return wt, &state.WorktreeIdentity{InstanceID: id, Key: key}, nil
}

type runFlags struct {
	inputs       []string
	inputsFile   string
	worktree     string
	continueFrom string
	resume       string
	approve      string
	reject       string
	comment      string
	answer       string
	interactive  bool
}

func (a *App) runCommand() *cobra.Command {
	f := &runFlags{}
	c := &cobra.Command{
		Use:   "run <workflow-id> [--input k=v ...] [--continue-from <run-id>]",
		Short: "定義スナップショットを凍結してワークフローを実行する（--resume <run-id> で承認・再開）",
		Long: `ワークフローを実行する。開始時に依存する定義一式を .state/runs/<run-id>/definition-snapshot/ へ凍結し、
その実行（--resume による再開を含む）は常にスナップショットだけを参照する。

  yesand run <workflow-id> [--input key=value]... [--inputs-file FILE] [--worktree PATH | --continue-from RUN_ID] [--interactive]
  yesand run --resume <run-id> [--approve KEY | --reject KEY] [--comment TEXT] [--interactive]
  yesand run --resume <run-id> --answer KEY=TEXT

KEY は判断待ちの実行キー（例: approve#1）。判断待ちが 1 件だけなら、そのステップ ID や escalation でもよい。
終了コード: 0 成功 / 1 失敗 / 2 使い方・定義エラー / 3 人間の判断待ちで一時停止`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if f.resume != "" {
				if len(args) > 0 {
					return usagef("--resume と <workflow-id> は同時に指定できません")
				}
				return a.resumeRun(f)
			}
			if len(args) == 0 {
				return usagef("<workflow-id> を指定してください")
			}
			if f.approve != "" || f.reject != "" || f.answer != "" {
				return usagef("--approve / --reject / --answer は --resume と一緒に指定してください")
			}
			return a.startRun(args[0], f)
		},
	}
	fl := c.Flags()
	fl.StringArrayVar(&f.inputs, "input", nil, "入力パラメータ key=value（複数可）")
	fl.StringVar(&f.inputsFile, "inputs-file", "", "入力パラメータの YAML / JSON ファイル")
	fl.StringVar(&f.worktree, "worktree", "", "worktree を作らず、このディレクトリで作業する")
	fl.StringVar(&f.continueFrom, "continue-from", "", "終了済みの実行（のチェーンの先端）の worktree と名前付きセッションを引き継ぐ")
	fl.StringVar(&f.resume, "resume", "", "中断・判断待ちの実行を再開する")
	fl.StringVar(&f.approve, "approve", "", "判断待ちを承認する")
	fl.StringVar(&f.reject, "reject", "", "判断待ちを却下する")
	fl.StringVar(&f.comment, "comment", "", "承認・却下のコメント")
	fl.StringVar(&f.answer, "answer", "", "ワーカーの質問に回答する（KEY=回答）")
	fl.BoolVar(&f.interactive, "interactive", false, "端末で承認・回答を受け付ける")
	return c
}

func (a *App) yesandPath() string {
	if a.Executable == nil {
		return ""
	}
	p, err := a.Executable()
	if err != nil {
		return ""
	}
	if r, err := filepath.EvalSymlinks(p); err == nil {
		p = r
	}
	return p
}

func gitHead(dir string) string {
	out, err := gitx.Git(dir, []string{"rev-parse", "HEAD"}, nil)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func (a *App) startRun(workflowID string, f *runFlags) (err error) {
	if !flowIDRE.MatchString(workflowID) {
		return usagef("workflow-id が不正です: %s", workflowID)
	}
	if f.continueFrom != "" && f.worktree != "" {
		return usagef("--continue-from と --worktree は同時に指定できません")
	}
	if f.continueFrom != "" && !state.ValidRunID(f.continueFrom) {
		return usagef("不正な実行 ID です: %s", f.continueFrom)
	}
	dir, liveRoot, err := a.openDir()
	if err != nil {
		return err
	}
	defer liveRoot.Close()
	provided, err := a.inputs(f.inputsFile, f.inputs)
	if err != nil {
		return err
	}
	runID := state.NewRunID(workflowID)
	runDir := state.RunDir(dir, runID)
	saved := false
	// 状態を保存する前に失敗したら、凍結したスナップショットを残さない
	defer func() {
		if !saved {
			_ = os.RemoveAll(runDir)
		}
	}()
	// 実行開始時に依存する定義一式を凍結し、以後の検証・入力の解決・worktree の準備・実行はすべてスナップショットから行う
	if _, err := snapshot.Freeze(liveRoot, workflowID, snapshot.Dir(runDir)); err != nil {
		return &UsageError{Msg: err.Error()}
	}
	snapRoot, err := os.OpenRoot(snapshot.Dir(runDir))
	if err != nil {
		return err
	}
	defer snapRoot.Close()
	cfg, err := config.Load(snapRoot)
	if err != nil {
		return &UsageError{Msg: err.Error()}
	}
	if err := a.assertValid(snapRoot, cfg, "定義ファイル"); err != nil {
		return err
	}
	repo, err := defs.OpenRepo(snapshot.Dir(runDir))
	if err != nil {
		return err
	}
	defer repo.Close()
	wf, err := repo.Workflow(workflowID)
	if err != nil {
		return &UsageError{Msg: err.Error()}
	}
	inputs, err := engine.ResolveInputs(wf.Inputs, provided, wf.Def.RelPath)
	if err != nil {
		return &UsageError{Msg: err.Error()}
	}
	now := state.Now()
	st := &state.RunState{RunID: runID, WorkflowID: workflowID, Status: "running", Inputs: inputs, CreatedAt: now, UpdatedAt: now,
		Options: state.Options{Executor: "orca"}}

	var lock *lifecycle.Lock
	defer func() { lock.Release() }()
	if f.continueFrom != "" {
		// チェーンのロックを取って、先端の確認から実行の終わりまでを、他の継続実行・再開・片付けと重ならないようにする
		lock, err = lifecycle.LockChain(dir, f.continueFrom)
		if err != nil {
			return &UsageError{Msg: err.Error()}
		}
		from, err := lifecycle.Inherit(dir, f.continueFrom, st)
		if err != nil {
			return &UsageError{Msg: err.Error()}
		}
		if fi, err := os.Stat(st.Worktree); err != nil || !fi.IsDir() {
			return usagef("引き継ぐ worktree %s がありません", st.Worktree)
		}
		fmt.Fprintf(a.Stderr, "実行 %s を引き継ぎます\n", from.RunID)
	} else {
		if err := a.prepareWorktree(dir, cfg, wf, inputs, runID, f.worktree, st); err != nil {
			return err
		}
		st.BaseCommit = gitHead(st.Worktree)
	}
	store, err := state.NewStore(dir, st)
	if err != nil {
		return err
	}
	store.Mu.Lock()
	store.Save()
	store.Mu.Unlock()
	saved = true
	fmt.Fprintf(a.Stderr, "実行 ID: %s\n作業ディレクトリ: %s\n", runID, st.Worktree)
	return a.execute(dir, cfg, store, f.interactive, lock)
}

func (a *App) prepareWorktree(dir string, cfg *config.Config, wf *defs.Flow, inputs map[string]any, runID, override string, st *state.RunState) error {
	ectx := map[string]any{"inputs": inputs, "run": map[string]any{"id": runID}}
	interp := func(s string) (string, error) {
		v, err := expr.InterpolateString(s, ectx, nil)
		if err != nil {
			return "", usagef("workspace を展開できません: %v", err)
		}
		return v, nil
	}
	var projectID string
	if wf.Workspace != nil && wf.Workspace.Project != "" {
		p, err := interp(wf.Workspace.Project)
		if err != nil {
			return err
		}
		projectID = p
	}
	st.Project = projectID
	if override != "" {
		wt, err := filepath.Abs(override)
		if err != nil {
			return err
		}
		if fi, err := os.Stat(wt); err != nil || !fi.IsDir() {
			return usagef("--worktree %s がありません", wt)
		}
		st.Worktree = wt
		return nil
	}
	if projectID == "" {
		return usagef("ワークフロー %s に workspace.project がないため、--worktree で作業ディレクトリを指定してください", wf.Def.ID())
	}
	if projectID == projects.ControlID {
		st.Worktree = dir
		return nil
	}
	repos, err := projects.ListRepos(orca.NewClient(cfg, ""))
	if err != nil {
		return err
	}
	p, err := projects.Resolve(dir, repos, projectID)
	if err != nil {
		return &UsageError{Msg: err.Error()}
	}
	st.ProjectRepo = &state.ProjectRepo{ID: p.ID, DisplayName: p.DisplayName, CanonicalKey: p.CanonicalKey, Path: p.Path}
	name := wf.Def.ID() + "-" + runID[len(runID)-6:]
	if wf.Workspace.Name != "" {
		if name, err = interp(wf.Workspace.Name); err != nil {
			return err
		}
	}
	var base string
	if wf.Workspace.BaseBranch != "" {
		if base, err = interp(wf.Workspace.BaseBranch); err != nil {
			return err
		}
	} else {
		base = projects.DefaultBranch(p.Path)
	}
	mk := a.newWorktree
	if mk == nil {
		mk = defaultWorktree
	}
	wt, id, err := mk(cfg, p.Path, name, base, fmt.Sprintf("ワークフロー %s の実行 %s", wf.Def.ID(), runID))
	if err != nil {
		return err
	}
	st.Worktree = wt
	st.WorktreeCreated = true
	st.WorktreeIdentity = id
	return nil
}

func (a *App) resumeRun(f *runFlags) error {
	if !state.ValidRunID(f.resume) {
		return usagef("不正な実行 ID です: %s", f.resume)
	}
	if f.approve != "" && f.reject != "" {
		return usagef("--approve と --reject は同時に指定できません")
	}
	if f.answer != "" && (f.approve != "" || f.reject != "") {
		return usagef("--answer と --approve / --reject は同時に指定できません")
	}
	// 再開は、定義ディレクトリの位置だけを使い、定義と設定は開始時に凍結したスナップショットから読む
	dir, liveRoot, err := a.openDir()
	if err != nil {
		return err
	}
	liveRoot.Close()
	store, err := state.Load(dir, f.resume)
	if err != nil {
		return &UsageError{Msg: err.Error()}
	}
	if store.State.Closed {
		return usagef("実行 %s は yesand close で片付け済みです", f.resume)
	}
	if f.answer != "" {
		i := strings.IndexByte(f.answer, '=')
		if i <= 0 {
			return usagef("--answer は KEY=回答 の形式です")
		}
		// 再開時の質問の取り下げと排他にし、ロックを取ってから状態を読み直して、回答待ちであることを確かめる
		unlock, err := state.LockAnswers(store.Dir)
		if err != nil {
			return err
		}
		defer unlock()
		if store, err = state.Load(dir, f.resume); err != nil {
			return err
		}
		key, err := state.ResolvePendingKey(store.State.Pending, f.answer[:i], "question")
		if err != nil {
			return &UsageError{Msg: "回答待ちの質問がありません: " + err.Error()}
		}
		file := engine.AnswerFile(store.Dir, key)
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			return err
		}
		tmp := file + ".tmp"
		if err := os.WriteFile(tmp, []byte(f.answer[i+1:]), 0o600); err != nil {
			return err
		}
		if err := os.Rename(tmp, file); err != nil {
			return err
		}
		fmt.Fprintln(a.Stderr, "回答を記録しました。実行中の yesand run がワーカーへ返信します。")
		return nil
	}
	// チェーンのロックを実行の終わりまで持ち、片付けや継続実行の開始と重ならないようにする。ロックを取ってから状態を読み直して確かめる
	lock, err := lifecycle.LockChain(dir, f.resume)
	if err != nil {
		return &UsageError{Msg: err.Error()}
	}
	defer lock.Release()
	store, err = state.Load(dir, f.resume)
	if err != nil {
		return err
	}
	s := store.State
	if s.Closed {
		return usagef("実行 %s は yesand close で片付け済みです", f.resume)
	}
	if s.Status == "running" && lifecycle.PIDAlive(s.PID) && s.PID != os.Getpid() {
		return usagef("実行 %s は実行中です（pid %d）", f.resume, s.PID)
	}
	if s.Status == "succeeded" || s.Status == "failed" {
		return usagef("実行 %s は終了済みです（%s）", f.resume, s.Status)
	}
	snapRoot, err := os.OpenRoot(snapshot.Dir(store.Dir))
	if err != nil {
		return fmt.Errorf("実行 %s の定義スナップショットを開けません: %w", f.resume, err)
	}
	defer snapRoot.Close()
	cfg, err := config.Load(snapRoot)
	if err != nil {
		return err
	}
	if err := a.assertValid(snapRoot, cfg, "定義スナップショット"); err != nil {
		return err
	}
	// キーの解決と検証をすべて済ませてから、判断を記録する
	key, decision := f.approve, "approved"
	if f.reject != "" {
		key, decision = f.reject, "rejected"
	}
	store.Mu.Lock()
	if key != "" {
		resolved, err := state.ResolvePendingKey(s.Pending, key, "approval", "escalation")
		if err != nil {
			store.Mu.Unlock()
			return &UsageError{Msg: err.Error()}
		}
		store.Decide(resolved, decision, f.comment)
	}
	unresolved := 0
	for _, p := range s.Pending {
		if p.Kind != "question" {
			unresolved++
		}
	}
	store.Mu.Unlock()
	if unresolved > 0 {
		a.printPending(s)
		return exitCode(ExitWaiting)
	}
	return a.execute(dir, cfg, store, f.interactive, lock)
}

func (a *App) printPending(s *state.RunState) {
	lines := []string{"", "人間の判断を待っています:"}
	for _, p := range s.Pending {
		lines = append(lines, fmt.Sprintf("- [%s] %s", p.Kind, p.Key), "  "+p.Message)
		if p.Details != nil {
			lines = append(lines, "  詳細: "+value.JSON(p.Details, false))
		}
		if p.Kind == "question" {
			lines = append(lines, fmt.Sprintf("  回答: yesand run --resume %s --answer '%s=<回答>'", s.RunID, p.Key))
		} else {
			lines = append(lines,
				fmt.Sprintf("  承認: yesand run --resume %s --approve '%s'", s.RunID, p.Key),
				fmt.Sprintf("  却下: yesand run --resume %s --reject '%s' [--comment '<理由>']", s.RunID, p.Key))
		}
	}
	fmt.Fprintln(a.Stderr, strings.Join(lines, "\n"))
}

// releaseSessions は実行終了時に、この実行が起動したワーカーのターミナルを閉じる。
// 名前付きセッションの会話は継続実行のために残し、複製した認証情報だけを消す。Mu を持たずに呼ぶ。
func (a *App) releaseSessions(cfg *config.Config, store *state.Store, ex engine.WorkerExecutor) {
	store.Mu.Lock()
	st := store.State
	var all []*state.WorkerSession
	for _, r := range st.Sessions {
		all = append(all, r.Live)
	}
	for _, e := range st.Journal {
		all = append(all, e.Session)
		if e.Result != nil {
			all = append(all, e.Result.Session)
		}
	}
	type target struct {
		id string
		s  state.WorkerSession
	}
	var targets []target
	seen := map[string]bool{}
	for _, s := range all {
		if s == nil || s.Closed {
			continue
		}
		id := s.TerminalHandle
		if id == "" {
			id = s.DispatchID
		}
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		targets = append(targets, target{id, *s})
	}
	store.Mu.Unlock()
	stopped := map[string]bool{}
	for _, t := range targets {
		s := t.s
		stopped[t.id] = ex.Release(&s)
	}
	cleanOK := ex.Cleanup()
	store.Mu.Lock()
	defer store.Mu.Unlock()
	if !cleanOK {
		st.StopUnconfirmed = true
	}
	var dirs []string
	for _, r := range st.Sessions {
		dirs = append(dirs, r.LaunchDir)
		if r.Live == nil || r.Live.Closed {
			continue
		}
		id := r.Live.TerminalHandle
		if id == "" {
			id = r.Live.DispatchID
		}
		if ok, tried := stopped[id]; !tried || ok {
			r.Live.Closed = true
		}
	}
	for _, ok := range stopped {
		if !ok {
			st.StopUnconfirmed = true
		}
	}
	if st.StopUnconfirmed {
		fmt.Fprintln(a.Stderr, "警告: 停止を確認できないワーカーがあります。Orca でターミナルを確認してください（この実行からの継続実行と片付けはできません）")
	}
	launch.RemoveCopiedCredentials(cfg, dirs)
	store.Save()
}

func (a *App) execute(dir string, cfg *config.Config, store *state.Store, interactive bool, lock *lifecycle.Lock) error {
	store.Mu.Lock()
	st := store.State
	st.Status = "running"
	st.PID = os.Getpid()
	st.Error = ""
	store.Save()
	store.Event("run_start", map[string]any{"workflow": st.WorkflowID})
	store.Mu.Unlock()

	snapRepo, err := defs.OpenRepo(snapshot.Dir(store.Dir))
	if err != nil {
		return err
	}
	defer snapRepo.Close()
	mk := a.newExecutor
	if mk == nil {
		mk = defaultExecutor
	}
	ex := mk(cfg, store, a.Environ)
	deps := engine.Deps{
		ControlDir: dir, Repo: snapRepo, Config: cfg, Store: store, Workers: ex, Commands: engine.ShellRunner{},
		Log: func(m string) { fmt.Fprintln(a.Stderr, m) }, YesandPath: a.yesandPath(), Environ: a.Environ,
	}
	if interactive && isTerminal(a.Stdin) {
		deps.Prompt = a.prompter()
	}
	eng := engine.New(deps)
	engine.AcceptCommands()
	// 中断（SIGINT・SIGTERM）は実行全体の中止としてエンジンに伝え、新しいコマンドの起動を締め切って実行中のコマンドを止める。
	// 中断を受け付けるのはワークフローの実行が終わるまで。受け付けの締め切りと終了状態の確定は sigMu で同期する
	// （締め切った後のシグナルは、片付けを止めずにそのまま終わる）。終了状態の保存とワーカーの停止は、ここで行う
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(sigs)
	var sigMu sync.Mutex
	accepting, interrupted := true, false
	cmdsStopped := make(chan bool, 1)
	finished := make(chan struct{})
	defer close(finished)
	go func() {
		for {
			select {
			case <-finished:
				return
			case <-sigs:
				sigMu.Lock()
				if !accepting || interrupted {
					sigMu.Unlock()
					continue
				}
				interrupted = true
				sigMu.Unlock()
				eng.Interrupt()
				cmdsStopped <- engine.StopRunningCommands()
			}
		}
	}()
	outcome, err := eng.RunWorkflow(st.WorkflowID, st.Inputs)
	sigMu.Lock()
	accepting = false
	wasInterrupted := interrupted
	sigMu.Unlock()
	if wasInterrupted {
		stopped := <-cmdsStopped
		a.releaseSessions(cfg, store, ex)
		store.Mu.Lock()
		if !stopped {
			st.StopUnconfirmed = true
			fmt.Fprintln(a.Stderr, "警告: 実行中のコマンドを停止できたことを確認できません。プロセスを確認してください")
		}
		st.Status = "interrupted"
		st.Error = ""
		store.Save()
		store.Event("run_interrupted", nil)
		store.Mu.Unlock()
		fmt.Fprintf(a.Stderr, "\n中断しました。再開: yesand run --resume %s\n", st.RunID)
		return exitCode(130)
	}
	if err != nil {
		var ps *engine.PauseSignal
		if errors.As(err, &ps) {
			store.Mu.Lock()
			st.Status = "waiting"
			store.Save()
			var keys []string
			for _, p := range st.Pending {
				keys = append(keys, p.Key)
			}
			store.Event("run_waiting", map[string]any{"pending": keys})
			store.Mu.Unlock()
			a.printJSON(map[string]any{"run_id": st.RunID, "workflow": st.WorkflowID, "status": "waiting", "pending": st.Pending})
			a.printPending(st)
			return exitCode(ExitWaiting)
		}
		// 予期しないエラーでも、起動したワーカーを止めてから失敗として保存する
		a.releaseSessions(cfg, store, ex)
		store.Mu.Lock()
		st.Status = "failed"
		st.Error = err.Error()
		store.Save()
		store.Mu.Unlock()
		return err
	}
	// ワーカーの停止と認証情報の片付けを終えてから、終了（継続実行できる状態）として保存する
	a.releaseSessions(cfg, store, ex)
	store.Mu.Lock()
	if outcome.Status == "success" {
		st.Status = "succeeded"
	} else {
		st.Status = "failed"
	}
	st.Outputs = outcome.Outputs
	st.Error = outcome.Reason
	store.Save()
	store.Event("run_finish", map[string]any{"status": st.Status, "error": outcome.Reason})
	store.Mu.Unlock()
	var errv any
	if st.Error != "" {
		errv = st.Error
	}
	result := map[string]any{"run_id": st.RunID, "workflow": st.WorkflowID, "status": st.Status, "worktree": st.Worktree, "outputs": st.Outputs, "error": errv}
	var refreshHint string
	if st.Status == "succeeded" {
		if r := a.markProjectForRefresh(dir, cfg, st); r != nil {
			result["project_index"] = map[string]any{"repo_id": r.ID, "display_name": r.DisplayName, "needs_refresh": true}
			refreshHint = fmt.Sprintf("\n対象プロジェクト %s の内容が変わった可能性があります。要約インデックスを更新してください（yesand projects list --stale-only --json で確認し、yesand projects update %s --summary-file <file> --token <refresh_token>）。\n", projects.Display(r.DisplayName), projects.Display(r.ID))
		}
	}
	a.printJSON(result)
	if refreshHint != "" {
		fmt.Fprint(a.Stderr, refreshHint)
	}
	if n := len(knowledge.ListRaw(dir)); n >= cfg.Knowledge.CurateThreshold {
		fmt.Fprintf(a.Stderr, "\n生の学びが %d 件たまっています（閾値 %d）。yesand run curate-knowledge でキュレーターを起動して整理してください。\n", n, cfg.Knowledge.CurateThreshold)
	}
	if st.Status != "succeeded" {
		return exitCode(ExitFailure)
	}
	return nil
}

// markProjectForRefresh は、外部プロジェクトを対象にした実行の成功時に、要約インデックスに更新が必要という印を付ける。
// 印を付けたリポジトリを返す（対象外・失敗なら nil）。失敗しても実行の結果は変えず、警告だけを出す。
func (a *App) markProjectForRefresh(dir string, cfg *config.Config, st *state.RunState) *state.ProjectRepo {
	if st.Project == "" || st.Project == projects.ControlID {
		return nil
	}
	r := st.ProjectRepo
	if r == nil {
		// --worktree で作業ディレクトリを指定した実行は、完了時に解決する
		repos, err := projects.ListRepos(orca.NewClient(cfg, ""))
		if err == nil {
			var p projects.Repo
			if p, err = projects.Resolve(dir, repos, st.Project); err == nil {
				r = &state.ProjectRepo{ID: p.ID, DisplayName: p.DisplayName, CanonicalKey: p.CanonicalKey, Path: p.Path}
			}
		}
		if err != nil {
			fmt.Fprintf(a.Stderr, "警告: 対象プロジェクト %s を解決できないため、要約インデックスに更新の印を付けられませんでした: %v\n", projects.Display(st.Project), err)
			return nil
		}
		// --worktree の作業先が、解決したプロジェクトのリポジトリ（またはその worktree）であるときだけ印を付ける
		if !projects.SameRepository(st.Worktree, r.Path) {
			fmt.Fprintf(a.Stderr, "警告: 作業ディレクトリ %s が対象プロジェクト %s のリポジトリに属することを確認できないため、要約インデックスに更新の印を付けませんでした\n", projects.Display(st.Worktree), projects.Display(r.DisplayName))
			return nil
		}
	}
	repo := projects.Repo{ID: r.ID, DisplayName: r.DisplayName, CanonicalKey: r.CanonicalKey, Path: r.Path}
	if err := projects.MarkNeedsRefresh(dir, repo); err != nil {
		fmt.Fprintf(a.Stderr, "警告: 要約インデックスに更新の印を付けられませんでした: %v\n", err)
		return nil
	}
	return r
}

func isTerminal(r any) bool {
	f, ok := r.(*os.File)
	if !ok {
		return false
	}
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

// prompter は端末で 1 行の回答を読む。入力は 1 つの読み取りループで受け、中止されたら入力待ちを取り消す。
func (a *App) prompter() func(string, <-chan struct{}) (string, error) {
	lines := make(chan string)
	go func() {
		sc := bufio.NewScanner(a.Stdin)
		for sc.Scan() {
			lines <- sc.Text()
		}
		close(lines)
	}()
	// 並列の分岐から同時に呼ばれても、表示する問いは 1 件ずつにし、入力はその 1 件に結び付ける
	turn := make(chan struct{}, 1)
	turn <- struct{}{}
	return func(msg string, abort <-chan struct{}) (string, error) {
		select {
		case <-turn:
		case <-abort:
			return "", errors.New("実行全体が中止されたため、入力待ちを取り消しました")
		}
		defer func() { turn <- struct{}{} }()
		fmt.Fprint(a.Stderr, msg)
		select {
		case l, ok := <-lines:
			if !ok {
				return "", errors.New("入力が終わりました")
			}
			return l, nil
		case <-abort:
			return "", errors.New("実行全体が中止されたため、入力待ちを取り消しました")
		}
	}
}
