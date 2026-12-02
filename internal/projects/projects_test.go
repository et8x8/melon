package projects

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/et8x8/melon/internal/engine/enginetest"
	"github.com/et8x8/melon/internal/orca"
)

func TestListReposFromOrca(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "orca")
	body := map[string]any{"ok": true, "result": map[string]any{"repos": []any{
		map[string]any{"id": "b", "displayName": "zeta", "path": "/r/zeta", "kind": "git", "gitRemoteIdentity": map[string]any{"canonicalKey": "github.com/x/zeta"}},
		map[string]any{"id": "f", "displayName": "folder", "path": "/r/folder", "kind": "folder"},
		map[string]any{"id": "a", "displayName": "alpha", "path": "/r/alpha", "kind": "git", "gitRemoteIdentity": nil},
		map[string]any{"id": "rel", "displayName": "rel", "path": "relative", "kind": "git"},
	}}}
	b, _ := json.Marshal(body)
	if err := os.WriteFile(bin+".json", b, 0o644); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" > \"$0.log\"\ncat \"$0.json\"\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	repos, err := ListRepos(&orca.Client{Cmd: bin, Environment: "local"})
	if err != nil {
		t.Fatal(err)
	}
	if len(repos) != 2 || repos[0].ID != "a" || repos[0].CanonicalKey != "" || repos[1].ID != "b" || repos[1].CanonicalKey != "github.com/x/zeta" {
		t.Fatalf("Git リポジトリ（絶対パス）だけを表示名順に返すべき: %+v", repos)
	}
	args, _ := os.ReadFile(bin + ".log")
	if strings.TrimSpace(string(args)) != "repo list --environment local --json" {
		t.Fatalf("呼び出し: %s", args)
	}
	if err := os.WriteFile(bin+".json", []byte(`{"ok":true,"result":{}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ListRepos(&orca.Client{Cmd: bin, Environment: "local"}); err == nil {
		t.Fatal("result.repos がない応答はエラーにするべき")
	}
}

func TestResolve(t *testing.T) {
	root := t.TempDir()
	repos := []Repo{
		{ID: "id-1", DisplayName: "app", CanonicalKey: "github.com/a/app", Path: "/r/app"},
		{ID: "id-2", DisplayName: "dup", CanonicalKey: "github.com/a/dup1", Path: "/r/dup1"},
		{ID: "id-3", DisplayName: "dup", CanonicalKey: "github.com/a/dup2", Path: "/r/dup2"},
		{ID: "id-4", DisplayName: "fork1", CanonicalKey: "github.com/a/same", Path: "/r/fork1"},
		{ID: "id-5", DisplayName: "fork2", CanonicalKey: "github.com/a/same", Path: "/r/fork2"},
		{ID: "id-6", DisplayName: "nokey", Path: "/r/nokey"},
		{ID: "id-7", DisplayName: "defs", Path: root},
		{ID: "app", DisplayName: "other", Path: "/r/other"},
	}
	for spec, want := range map[string]string{"id-1": "id-1", "github.com/a/app": "id-1", "dup": "", "id-2": "id-2", "github.com/a/dup2": "id-3", "nokey": "id-6", "app": "app"} {
		r, err := Resolve(root, repos, spec)
		if want == "" {
			if err == nil || !strings.Contains(err.Error(), "複数") || !strings.Contains(err.Error(), "id=id-2") || !strings.Contains(err.Error(), "path=/r/dup2") {
				t.Errorf("%s: displayName の重複は候補を示してエラーにするべき: %v", spec, err)
			}
			continue
		}
		if err != nil || r.ID != want {
			t.Errorf("%s: %v %+v（ID → canonicalKey → displayName の順に解決するべき）", spec, err, r)
		}
	}
	if _, err := Resolve(root, repos, "github.com/a/same"); err == nil || !strings.Contains(err.Error(), "canonicalKey") {
		t.Errorf("canonicalKey の重複もエラーにするべき: %v", err)
	}
	if _, err := Resolve(root, repos, ""); err == nil {
		t.Error("空の指定はエラー（canonicalKey のない Git リポジトリに空文字で一致させない）")
	}
	if _, err := Resolve(root, repos, "defs"); err == nil || !strings.Contains(err.Error(), ControlID) {
		t.Errorf("運用定義ディレクトリ自身は control を案内するべき: %v", err)
	}
	if _, err := Resolve(root, repos, "missing"); err == nil || !strings.Contains(err.Error(), "Orca に登録されていません") || strings.Contains(err.Error(), "id=id-7") {
		t.Errorf("未登録は候補（運用定義ディレクトリ自身を除く）を示すべき: %v", err)
	}
}

func TestDefaultBranchAndHead(t *testing.T) {
	repo := enginetest.GitRepo(t, map[string]string{"a.txt": "a"})
	if b := DefaultBranch(repo); b != "main" {
		t.Fatalf("origin/HEAD がなければ現在のブランチ: %s", b)
	}
	enginetest.Git(t, repo, "checkout", "-q", "-b", "feature/x")
	if b := DefaultBranch(repo); b != "feature/x" {
		t.Fatalf("現在のブランチ: %s", b)
	}
	head := enginetest.Git(t, repo, "rev-parse", "HEAD")
	enginetest.Git(t, repo, "update-ref", "refs/remotes/origin/release/1.x", head)
	enginetest.Git(t, repo, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/release/1.x")
	if b := DefaultBranch(repo); b != "release/1.x" {
		t.Fatalf("origin/HEAD のブランチ（リモート名の接頭辞だけを除く）: %s", b)
	}
	enginetest.Git(t, repo, "symbolic-ref", "--delete", "refs/remotes/origin/HEAD")
	enginetest.Git(t, repo, "checkout", "-q", "--detach")
	if b := DefaultBranch(repo); b != "main" {
		t.Fatalf("detached HEAD では main: %s", b)
	}
	if h := Head(repo); h != head {
		t.Fatalf("HEAD: %s != %s", h, head)
	}
	if h := Head(t.TempDir()); h != "" {
		t.Fatalf("Git リポジトリでなければ空: %s", h)
	}
}

func TestIndexAndStaleness(t *testing.T) {
	root := t.TempDir()
	r := Repo{ID: "11111111-2222-3333-4444-555555555555", DisplayName: "app", CanonicalKey: "k", Path: "/r/app"}
	ttl := 24 * time.Hour
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)

	e, err := LoadEntry(root, r.ID)
	if e != nil || err != nil || Staleness(e, err, ttl, "h1", now) != ReasonMissing {
		t.Fatalf("未作成は missing: %v %v", e, err)
	}
	if err := MarkNeedsRefresh(root, r); err != nil {
		t.Fatal(err)
	}
	e, err = LoadEntry(root, r.ID)
	if err != nil || e.Summary != "" || !e.NeedsRefresh || Staleness(e, err, ttl, "h1", now) != ReasonMissing {
		t.Fatalf("要約のないエントリは missing のまま: %+v %v", e, err)
	}
	if _, rej, err := UpdateSummary(root, r, "要約", &Token{Seq: 1, Head: "h1"}, fixedHead("h1"), now.Add(-ttl)); err != nil || rej != "" {
		t.Fatal(err)
	}
	e, err = LoadEntry(root, r.ID)
	if err != nil || e.NeedsRefresh || e.IndexedHead != "h1" || e.UpdatedAt != "2026-12-01T12:00:00Z" || e.Path != "/r/app" {
		t.Fatalf("更新で印を消し、HEAD と時刻を記録する: %+v", e)
	}
	if got := Staleness(e, nil, ttl, "h1", now); got != "" {
		t.Fatalf("ちょうど TTL は期限内: %s", got)
	}
	if got := Staleness(e, nil, ttl, "h1", now.Add(time.Second)); got != ReasonTTLExpired {
		t.Fatalf("TTL を過ぎたら ttl_expired: %s", got)
	}
	if got := Staleness(e, nil, ttl, "h2", now); got != ReasonHeadChanged {
		t.Fatalf("HEAD が変わったら head_changed: %s", got)
	}
	if got := Staleness(e, nil, ttl, "", now); got != "" {
		t.Fatalf("現在の HEAD が取れなければ比べない: %s", got)
	}
	if err := MarkNeedsRefresh(root, r); err != nil {
		t.Fatal(err)
	}
	e, _ = LoadEntry(root, r.ID)
	if e.Summary != "要約" || e.IndexedHead != "h1" || e.UpdatedAt != "2026-12-01T12:00:00Z" {
		t.Fatalf("印付けは要約・時刻・HEAD を変えない: %+v", e)
	}
	if got := Staleness(e, nil, ttl, "h2", now.Add(time.Hour)); got != ReasonNeedsRefresh {
		t.Fatalf("理由は needs_refresh が ttl_expired・head_changed より先: %s", got)
	}

	// 壊れたエントリは unreadable。更新で作り直す
	p := filepath.Join(IndexDir(root), FileName(r.ID))
	if err := os.WriteFile(p, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	e, err = LoadEntry(root, r.ID)
	if Staleness(e, err, ttl, "", now) != ReasonUnreadable {
		t.Fatalf("壊れたエントリは unreadable: %v", err)
	}
	if _, _, err := UpdateSummary(root, r, "新しい要約", &Token{}, fixedHead(""), now); err != nil {
		t.Fatal(err)
	}
	if e, err = LoadEntry(root, r.ID); err != nil || e.Summary != "新しい要約" {
		t.Fatalf("%+v %v", e, err)
	}
	if st, _ := os.Stat(p); st.Mode().Perm() != 0o600 {
		t.Fatalf("エントリは 0600: %v", st.Mode())
	}
}

func TestFileNameIsSafe(t *testing.T) {
	if got := FileName("537f8f1a-edd4-4d31-991a-e9a177885b36"); got != "537f8f1a-edd4-4d31-991a-e9a177885b36.json" {
		t.Fatal(got)
	}
	for _, id := range []string{"../x", "a/b", ".hidden", "", strings.Repeat("a", 200)} {
		got := FileName(id)
		if !strings.HasPrefix(got, "sha256-") || strings.ContainsAny(got, "/\\") {
			t.Errorf("%q: %s", id, got)
		}
	}
}

func TestIndexRefusesSymlinkedDir(t *testing.T) {
	root := t.TempDir()
	other := t.TempDir()
	if err := os.Symlink(other, filepath.Join(root, ".state")); err != nil {
		t.Fatal(err)
	}
	if err := MarkNeedsRefresh(root, Repo{ID: "x", Path: "/r/x"}); err == nil {
		t.Fatal(".state がシンボリックリンクなら書き込まない")
	}
	if entries, _ := os.ReadDir(other); len(entries) != 0 {
		t.Fatalf("リンク先に書き込んではならない: %v", entries)
	}
}

func TestUpdateKeepsMarkAddedWhileSummarizing(t *testing.T) {
	root := t.TempDir()
	r := Repo{ID: "id", Path: "/r/app"}
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	head := strings.Repeat("a", 40)
	if err := MarkNeedsRefresh(root, r); err != nil {
		t.Fatal(err)
	}
	e, _ := LoadEntry(root, r.ID)
	start := CurrentToken(e, head) // 更新エージェントが要約の作成を始めた時点
	if start.String() != "1:"+head {
		t.Fatal(start.String())
	}
	// 作成中に別の実行が完了して新しい印が付く（HEAD は変わらない）
	if err := MarkNeedsRefresh(root, r); err != nil {
		t.Fatal(err)
	}
	got, rej, err := UpdateSummary(root, r, "古い内容の要約", &start, fixedHead(head), now)
	if err != nil || rej != RejectSeq || got.Summary != "" || !got.NeedsRefresh || got.RefreshSeq != 2 {
		t.Fatalf("作成中に新しい印が付いたら、何も変えずに保存しない: %+v %q", got, rej)
	}
	// 新しい版の要約が先に保存され、古い版の保存が後から来る
	latest, _ := LoadEntry(root, r.ID)
	newer := CurrentToken(latest, head)
	if _, rej, _ = UpdateSummary(root, r, "最新の要約", &newer, fixedHead(head), now); rej != "" {
		t.Fatalf("版が一致すれば保存して印を消す: %q", rej)
	}
	if _, rej, _ = UpdateSummary(root, r, "古い内容の要約", &start, fixedHead(head), now.Add(time.Minute)); rej != RejectSeq {
		t.Fatalf("古い版の保存は拒否する: %q", rej)
	}
	// 同じ版から始めた 2 つの更新は、先に保存したほうだけが通る
	cur, _ := LoadEntry(root, r.ID)
	same := CurrentToken(cur, head)
	if _, rej, _ = UpdateSummary(root, r, "並行 1", &same, fixedHead(head), now); rej != "" {
		t.Fatal(rej)
	}
	if _, rej, _ = UpdateSummary(root, r, "並行 2", &same, fixedHead(head), now); rej != RejectSeq {
		t.Fatalf("同じ版からの 2 回目の保存は拒否する: %q", rej)
	}
	e2, _ := LoadEntry(root, r.ID)
	if e2.Summary != "並行 1" || e2.NeedsRefresh {
		t.Fatalf("先に保存した要約を保つ: %+v", e2)
	}
}

func TestUpdateRejectsSummaryOfOldHead(t *testing.T) {
	root := t.TempDir()
	r := Repo{ID: "id", Path: "/r/app"}
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	oldHead, newHead := strings.Repeat("a", 40), strings.Repeat("b", 40)
	if _, rej, _ := UpdateSummary(root, r, "最初", &Token{Head: oldHead}, fixedHead(oldHead), now); rej != "" {
		t.Fatal(rej)
	}
	e, _ := LoadEntry(root, r.ID)
	before := CurrentToken(e, oldHead) // 更新前の HEAD で要約を作り始める
	// ワークフロー外で HEAD が進み（印は付かない）、更新後の HEAD の要約が先に保存される
	after := CurrentToken(e, newHead)
	if _, rej, _ := UpdateSummary(root, r, "更新後の要約", &after, fixedHead(newHead), now); rej != "" {
		t.Fatal(rej)
	}
	// 更新前の HEAD の要約が後から届いても上書きしない
	if _, rej, _ := UpdateSummary(root, r, "更新前の要約", &before, fixedHead(newHead), now.Add(time.Minute)); rej == "" {
		t.Fatal("古い HEAD の要約は拒否する")
	}
	e, _ = LoadEntry(root, r.ID)
	if e.Summary != "更新後の要約" || e.IndexedHead != newHead || Staleness(e, nil, time.Hour, newHead, now) != "" {
		t.Fatalf("新しい要約と鮮度を保つ: %+v", e)
	}
	// 版は同じでも、保存時の HEAD が作成開始時と違えば拒否する
	e, _ = LoadEntry(root, r.ID)
	if _, rej, _ := UpdateSummary(root, r, "x", ptr(CurrentToken(e, newHead)), fixedHead(oldHead), now); rej != RejectHead {
		t.Fatalf("HEAD の不一致: %q", rej)
	}
}

func TestParseToken(t *testing.T) {
	sha := strings.Repeat("b", 40)
	for in, want := range map[string]Token{"0:": {}, "3:" + sha: {Seq: 3, Head: sha}} {
		if got, err := ParseToken(in); err != nil || got != want {
			t.Errorf("%s: %+v %v", in, got, err)
		}
	}
	for _, bad := range []string{"", "x:", "1", "-1:", "01:", "1:zz", "1:" + sha + "\n"} {
		if _, err := ParseToken(bad); err == nil {
			t.Errorf("%q はエラー", bad)
		}
	}
}

func TestLargeEscapedSummaryRoundTrips(t *testing.T) {
	root := t.TempDir()
	r := Repo{ID: "id", Path: "/r/app"}
	summary := strings.Repeat("\x01", MaxSummaryBytes) // JSON では 1 バイトが 6 バイト（\u0001）になる
	if _, _, err := UpdateSummary(root, r, summary, nil, fixedHead(""), time.Now()); err != nil {
		t.Fatal(err)
	}
	e, err := LoadEntry(root, r.ID)
	if err != nil || e.Summary != summary {
		t.Fatalf("上限内の要約は保存後も読めるべき: %v", err)
	}
}

func TestDisplayNeutralizesControlCharacters(t *testing.T) {
	got := Display("a\x1b[31mb\nc\u202ed\u0085e\tf")
	if got != `a\x1b[31mb\x0ac\u202ed\u0085e\x09f` {
		t.Fatal(got)
	}
	if Display("日本語 app/x-1") != "日本語 app/x-1" {
		t.Fatal("通常の文字はそのまま")
	}
}

func TestSameRepository(t *testing.T) {
	repo := enginetest.GitRepo(t, map[string]string{"a.txt": "a"})
	wt := filepath.Join(t.TempDir(), "wt")
	enginetest.Git(t, repo, "worktree", "add", "-q", "-b", "w", wt)
	other := enginetest.GitRepo(t, map[string]string{"b.txt": "b"})
	if !SameRepository(repo, repo) || !SameRepository(wt, repo) || !SameRepository(filepath.Join(repo, "."), repo) {
		t.Fatal("同じリポジトリとそのリンクされた worktree は同じ")
	}
	if SameRepository(other, repo) || SameRepository(t.TempDir(), repo) {
		t.Fatal("別のリポジトリ・Git でないディレクトリは違う")
	}
}

func fixedHead(h string) func() string { return func() string { return h } }

func ptr(t Token) *Token { return &t }

func TestUpdateReadsHeadAfterLock(t *testing.T) {
	root := t.TempDir()
	repo := enginetest.GitRepo(t, map[string]string{"a.txt": "a"})
	r := Repo{ID: "id", Path: repo}
	start := Token{Head: Head(repo)}
	// 別の更新がインデックスのロックを持っている間に、更新を始める
	dir, err := ensureDir(root)
	if err != nil {
		t.Fatal(err)
	}
	unlock, err := lock(dir)
	if err != nil {
		t.Fatal(err)
	}
	type res struct {
		rej string
		err error
	}
	done := make(chan res, 1)
	go func() {
		_, rej, err := UpdateSummary(root, r, "古い HEAD の要約", &start, func() string { return Head(repo) }, time.Now())
		done <- res{rej, err}
	}()
	time.Sleep(200 * time.Millisecond)
	select {
	case <-done:
		t.Fatal("ロックを持っている間は保存できない")
	default:
	}
	// ロック待ちの間に HEAD が進む
	enginetest.Write(t, repo, "a.txt", "b")
	enginetest.Git(t, repo, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "-am", "x")
	unlock()
	got := <-done
	if got.err != nil || got.rej != RejectHead {
		t.Fatalf("ロックを取った後に HEAD を読み直して拒否するべき: %+v", got)
	}
	if e, _ := LoadEntry(root, r.ID); e != nil {
		t.Fatalf("拒否したら何も書かない: %+v", e)
	}
	// トークンなしは、ロックの下で読んだ現在の HEAD で保存する
	e, rej, err := UpdateSummary(root, r, "現在の要約", nil, func() string { return Head(repo) }, time.Now())
	if err != nil || rej != "" || e.IndexedHead != Head(repo) || e.RefreshSeq != 1 {
		t.Fatalf("%+v %q %v", e, rej, err)
	}
}
