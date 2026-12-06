package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/et8x8/melon/internal/engine/enginetest"
	"github.com/et8x8/melon/internal/projects"
)

func (h *harness) jsonList() []map[string]any {
	var l []map[string]any
	if err := json.Unmarshal(h.out.Bytes(), &l); err != nil {
		h.t.Fatalf("JSON の配列ではありません: %v\n%s\n%s", err, h.out, h.errb)
	}
	return l
}

func TestProjectsListAndUpdate(t *testing.T) {
	h := newHarness(t, nil)
	dir := filepath.Join(t.TempDir(), "defs")
	h.run("init", dir)
	if _, err := os.Stat(filepath.Join(dir, "projects")); err == nil {
		t.Fatal("projects/ の雛形は作らない")
	}
	repo := enginetest.GitRepo(t, map[string]string{"a.txt": "a"})
	other := enginetest.GitRepo(t, map[string]string{"b.txt": "b"})
	realDir, _ := filepath.EvalSymlinks(dir)
	log := fakeOrca(t, dir,
		gitRepo(appRepoID, "app", "example.com/app", repo),
		gitRepo("22222222-2222-3333-4444-555555555555", "other", "", other),
		gitRepo("33333333-2222-3333-4444-555555555555", "defs", "", realDir),
		map[string]any{"id": "f", "displayName": "folder", "path": t.TempDir(), "kind": "folder"},
	)

	if code := h.run("projects", "list", "--json", "--dir", dir); code != 0 {
		t.Fatalf("%d %s", code, h.errb)
	}
	l := h.jsonList()
	if len(l) != 2 || l[0]["display_name"] != "app" || l[1]["display_name"] != "other" {
		t.Fatalf("Orca の Git リポジトリ（運用定義ディレクトリ自身・フォルダを除く）を一覧するべき: %v", l)
	}
	head := enginetest.Git(t, repo, "rev-parse", "HEAD")
	if l[0]["repo_id"] != appRepoID || l[0]["canonical_key"] != "example.com/app" || l[0]["path"] != repo ||
		l[0]["stale"] != true || l[0]["stale_reason"] != "missing" || l[0]["current_head"] != head || l[0]["summary"] != "" {
		t.Fatalf("要約が未作成なら stale（missing）: %v", l[0])
	}
	if b, _ := os.ReadFile(log); !strings.Contains(string(b), "repo list --environment local --json") {
		t.Fatalf("orca repo list --json を呼ぶべき: %s", b)
	}

	summaryFile := filepath.Join(t.TempDir(), "s.md")
	enginetest.Write(t, filepath.Dir(summaryFile), "s.md", "Go の CLI。\n詳細\n")
	if code := h.run("projects", "update", "example.com/app", "--summary-file", summaryFile, "--dir", dir); code != 0 {
		t.Fatalf("canonicalKey で更新できるべき: %d %s", code, h.errb)
	}
	if code := h.run("projects", "update", "other", "--summary", "別の要約", "--dir", dir); code != 0 {
		t.Fatalf("displayName で更新できるべき: %d %s", code, h.errb)
	}
	h.run("projects", "list", "--json", "--dir", dir)
	l = h.jsonList()
	if l[0]["stale"] != false || l[0]["stale_reason"] != "" || l[0]["summary"] != "Go の CLI。\n詳細" || l[0]["indexed_head"] != head || l[0]["needs_refresh"] != false || l[0]["updated_at"] == "" {
		t.Fatalf("更新後は最新: %v", l[0])
	}
	h.run("projects", "list", "--json", "--stale-only", "--dir", dir)
	if l = h.jsonList(); len(l) != 0 {
		t.Fatalf("更新が必要なものだけ（なければ空の配列）: %v", l)
	}
	if strings.TrimSpace(h.out.String()) != "[]" {
		t.Fatalf("空は [] で出力する: %s", h.out)
	}

	// HEAD が変わったら head_changed
	enginetest.Write(t, repo, "a.txt", "changed")
	enginetest.Git(t, repo, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "-am", "x")
	h.run("projects", "list", "--json", "--stale-only", "--dir", dir)
	if l = h.jsonList(); len(l) != 1 || l[0]["stale_reason"] != "head_changed" {
		t.Fatalf("HEAD の変化: %v", l)
	}
	if code := h.run("projects", "list", "--dir", dir); code != 0 || !strings.Contains(h.out.String(), "要更新: head_changed") || !strings.Contains(h.out.String(), "Go の CLI。") {
		t.Fatalf("テキスト出力: %s", h.out)
	}

	for _, c := range [][]string{
		{"projects", "update", "control", "--summary", "x"},
		{"projects", "update", "app"},
		{"projects", "update", "app", "--summary", "x", "--summary-file", summaryFile},
		{"projects", "update", "app", "--summary", "  "},
		{"projects", "update", "missing", "--summary", "x"},
		{"projects", "update", "defs", "--summary", "x"},
		{"projects", "add", "app", "--path", repo},
	} {
		if code := h.run(append(c, "--dir", dir)...); code != ExitUsage {
			t.Errorf("%v は使い方のエラー: %d %s", c, code, h.errb)
		}
	}

	// displayName の重複は候補を示してエラー
	setFakeOrcaRepos(t, strings.TrimSuffix(log, ".log"),
		gitRepo(appRepoID, "app", "example.com/app", repo),
		gitRepo("44444444-2222-3333-4444-555555555555", "app", "example.com/app-fork", other))
	if code := h.run("projects", "update", "app", "--summary", "x", "--dir", dir); code != ExitUsage ||
		!strings.Contains(h.errb.String(), "example.com/app-fork") || !strings.Contains(h.errb.String(), appRepoID) {
		t.Fatalf("重複: %d %s", code, h.errb)
	}
}

const projectCommandWorkflow = `---
id: touch
kind: workflow
description: x
---
workspace:
  project: "${inputs.project}"
inputs:
  project: { required: true }
  cmd: { required: true }
steps:
  - id: run
    type: command
    cmd: "${inputs.cmd}"
`

func TestRunResolvesProjectAndMarksIndex(t *testing.T) {
	h := newHarness(t, nil)
	dir, repo := setupProject(t, h)
	enginetest.Write(t, dir, "workflows/touch.yaml", projectCommandWorkflow)
	head := enginetest.Git(t, repo, "rev-parse", "HEAD")
	enginetest.Git(t, repo, "update-ref", "refs/remotes/origin/release/1.x", head)
	enginetest.Git(t, repo, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/release/1.x")
	if code := h.run("projects", "update", "app", "--summary", "最初の要約", "--dir", dir); code != 0 {
		t.Fatal(h.errb.String())
	}

	// 失敗した実行は印を付けない
	if code := h.run("run", "touch", "--input", "project=app", "--input", "cmd=false", "--dir", dir); code != ExitFailure {
		t.Fatalf("%d %s", code, h.errb)
	}
	if _, ok := h.json()["project_index"]; ok {
		t.Fatal("失敗した実行では印を付けない")
	}
	if e, _ := projects.LoadEntry(dir, appRepoID); e.NeedsRefresh {
		t.Fatal("失敗した実行では印を付けない")
	}

	// canonicalKey で指定。基点ブランチは origin/HEAD から決める
	if code := h.run("run", "touch", "--input", "project=example.com/app", "--input", "cmd=true", "--dir", dir); code != 0 {
		t.Fatalf("%d %s", code, h.errb)
	}
	if h.wtRepo != repo || h.wtBase != "release/1.x" {
		t.Fatalf("Orca のリポジトリのパスに、origin/HEAD のブランチを基点に worktree を作るべき: %s %s", h.wtRepo, h.wtBase)
	}
	res := h.json()
	pi, _ := res["project_index"].(map[string]any)
	if pi["repo_id"] != appRepoID || pi["display_name"] != "app" || pi["needs_refresh"] != true {
		t.Fatalf("成功した実行は要約インデックスに印を付けて知らせる: %v", res)
	}
	if !strings.Contains(h.errb.String(), "yesand projects update "+appRepoID) {
		t.Fatalf("要約の更新を案内するべき: %s", h.errb)
	}
	e, _ := projects.LoadEntry(dir, appRepoID)
	if !e.NeedsRefresh || e.Summary != "最初の要約" {
		t.Fatalf("印付けは要約を残す: %+v", e)
	}
	h.run("projects", "list", "--json", "--stale-only", "--dir", dir)
	if l := h.jsonList(); len(l) != 1 || l[0]["stale_reason"] != "needs_refresh" {
		t.Fatalf("%v", l)
	}
	if code := h.run("projects", "update", appRepoID, "--summary", "新しい要約", "--dir", dir); code != 0 {
		t.Fatal(h.errb.String())
	}
	if e, _ := projects.LoadEntry(dir, appRepoID); e.NeedsRefresh || e.Summary != "新しい要約" {
		t.Fatalf("更新で印を消す: %+v", e)
	}
}

func TestControlRunDoesNotCallOrca(t *testing.T) {
	h := newHarness(t, nil)
	dir := filepath.Join(t.TempDir(), "defs")
	h.run("init", dir)
	log := fakeOrca(t, dir)
	enginetest.Write(t, dir, "workflows/touch.yaml", projectCommandWorkflow)
	if code := h.run("run", "touch", "--input", "project=control", "--input", "cmd=true", "--dir", dir); code != 0 {
		t.Fatalf("%d %s", code, h.errb)
	}
	res := h.json()
	if _, ok := res["project_index"]; ok {
		t.Fatal("control は要約インデックスの対象外")
	}
	if _, err := os.Stat(log); err == nil {
		b, _ := os.ReadFile(log)
		t.Fatalf("control の実行では Orca に問い合わせない: %s", b)
	}
	if _, err := os.Stat(projects.IndexDir(dir)); err == nil {
		t.Fatal("control の実行では要約インデックスを作らない")
	}
}

func TestWorktreeOverrideMarksIndexAtCompletion(t *testing.T) {
	h := newHarness(t, nil)
	dir, repo := setupProject(t, h)
	enginetest.Write(t, dir, "workflows/touch.yaml", projectCommandWorkflow)
	if code := h.run("run", "touch", "--input", "project=app", "--input", "cmd=true", "--worktree", repo, "--dir", dir); code != 0 {
		t.Fatalf("%d %s", code, h.errb)
	}
	if h.wtRepo != "" {
		t.Fatal("--worktree では worktree を作らない")
	}
	if pi, _ := h.json()["project_index"].(map[string]any); pi["repo_id"] != appRepoID {
		t.Fatalf("--worktree の実行も、完了時にプロジェクトを解決して印を付ける: %s", h.out)
	}
}

func TestProjectsUpdateTokenAndDisplay(t *testing.T) {
	h := newHarness(t, nil)
	dir := filepath.Join(t.TempDir(), "defs")
	h.run("init", dir)
	repo := enginetest.GitRepo(t, map[string]string{"a.txt": "a"})
	fakeOrca(t, dir, gitRepo(appRepoID, "app\x1b[2J", "example.com/app", repo))
	h.run("projects", "list", "--json", "--dir", dir)
	token := h.jsonList()[0]["refresh_token"].(string)
	head := enginetest.Git(t, repo, "rev-parse", "HEAD")
	if token != "0:"+head {
		t.Fatalf("refresh_token は印の世代と現在の HEAD: %s", token)
	}
	// 要約の作成中に実行が完了して印が付く
	if err := projects.MarkNeedsRefresh(dir, projects.Repo{ID: appRepoID, DisplayName: "app", Path: repo}); err != nil {
		t.Fatal(err)
	}
	if code := h.run("projects", "update", appRepoID, "--summary", "old", "--token", token, "--dir", dir); code != ExitFailure || !strings.Contains(h.errb.String(), "保存しませんでした") {
		t.Fatalf("古いトークンでは保存せず、失敗として知らせる: %d %s %s", code, h.out, h.errb)
	}
	if strings.ContainsRune(h.errb.String(), 0x1b) {
		t.Fatalf("表示名の制御文字は無害化する: %q", h.errb)
	}
	h.run("projects", "list", "--json", "--dir", dir)
	if l := h.jsonList(); l[0]["summary"] != "" || l[0]["stale_reason"] != "missing" {
		t.Fatalf("古いトークンの保存は何も変えない: %v", l[0])
	}
	if code := h.run("projects", "update", appRepoID, "--summary", "s\x1b]0;x\x07", "--dir", dir); code != 0 || strings.ContainsRune(h.out.String(), 0x1b) {
		t.Fatalf("トークンなしは現在の状態で保存する（表示は無害化）: %d %q %s", code, h.out, h.errb)
	}
	if err := projects.MarkNeedsRefresh(dir, projects.Repo{ID: appRepoID, DisplayName: "app", Path: repo}); err != nil {
		t.Fatal(err)
	}
	h.run("projects", "list", "--dir", dir)
	if strings.ContainsRune(h.out.String(), 0x1b) || !strings.Contains(h.out.String(), `app\x1b[2J`) || !strings.Contains(h.out.String(), `s\x1b]0;x\x07`) {
		t.Fatalf("一覧の表示名・要約の制御文字は見える形にする: %q", h.out)
	}
	h.run("projects", "list", "--json", "--dir", dir)
	l := h.jsonList()
	if l[0]["stale_reason"] != "needs_refresh" || l[0]["summary"] != "s\x1b]0;x\x07" {
		t.Fatalf("JSON には元の値を出す: %v", l[0])
	}
	if code := h.run("projects", "update", appRepoID, "--summary", "s2", "--token", l[0]["refresh_token"].(string), "--dir", dir); code != 0 {
		t.Fatal(h.errb.String())
	}
	h.run("projects", "list", "--json", "--dir", dir)
	if l = h.jsonList(); l[0]["stale"] != false {
		t.Fatalf("最新のトークンなら印を消す: %v", l[0])
	}
	for _, bad := range []string{"x", "1:nothex", "01:"} {
		if code := h.run("projects", "update", appRepoID, "--summary", "s", "--token", bad, "--dir", dir); code != ExitUsage {
			t.Errorf("不正なトークン %q は使い方のエラー: %d", bad, code)
		}
	}
}

func TestWorktreeOverrideOutsideProjectIsNotMarked(t *testing.T) {
	h := newHarness(t, nil)
	dir, repo := setupProject(t, h)
	enginetest.Write(t, dir, "workflows/touch.yaml", projectCommandWorkflow)
	other := enginetest.GitRepo(t, map[string]string{"b.txt": "b"})
	if code := h.run("run", "touch", "--input", "project=app", "--input", "cmd=true", "--worktree", other, "--dir", dir); code != 0 {
		t.Fatalf("%d %s", code, h.errb)
	}
	if _, ok := h.json()["project_index"]; ok || !strings.Contains(h.errb.String(), "確認できない") {
		t.Fatalf("別のリポジトリを作業先にした実行は印を付けない: %s %s", h.out, h.errb)
	}
	if e, _ := projects.LoadEntry(dir, appRepoID); e != nil {
		t.Fatalf("%+v", e)
	}
	// 対象プロジェクトのリンクされた worktree なら印を付ける
	wt := filepath.Join(t.TempDir(), "wt")
	enginetest.Git(t, repo, "worktree", "add", "-q", "-b", "w", wt)
	if code := h.run("run", "touch", "--input", "project=app", "--input", "cmd=true", "--worktree", wt, "--dir", dir); code != 0 {
		t.Fatalf("%d %s", code, h.errb)
	}
	if pi, _ := h.json()["project_index"].(map[string]any); pi["repo_id"] != appRepoID {
		t.Fatalf("%s %s", h.out, h.errb)
	}
}
