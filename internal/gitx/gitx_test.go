package gitx_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/et8x8/melon/internal/engine/enginetest"
	"github.com/et8x8/melon/internal/gitx"
)

func TestAllowedPathsAndBaseline(t *testing.T) {
	dir := enginetest.GitRepo(t, map[string]string{"a.go": "x"})
	base := gitx.CaptureBaseline(dir, nil)
	enginetest.Write(t, dir, "pkg/b.go", "y")
	enginetest.Write(t, dir, "README.md", "z")
	changed := gitx.ChangedSince(dir, base, nil)
	v := gitx.CheckAllowedPaths(changed, []string{"**/*.go", "go.mod"})
	if len(changed) != 2 || len(v) != 1 || v[0] != "README.md" {
		t.Fatalf("changed=%v violations=%v", changed, v)
	}
}

func TestIdentityDetectsGitChanges(t *testing.T) {
	dir := enginetest.GitRepo(t, nil)
	before := gitx.Identity(dir)
	enginetest.Write(t, dir, ".git/hooks/pre-commit", "#!/bin/sh\n")
	if gitx.Identity(dir) == before {
		t.Fatal("hooks の追加を検出するべき")
	}
	_ = os.Symlink("/etc/passwd", filepath.Join(dir, ".git", "info", "evil"))
	if !strings.Contains(gitx.Identity(dir), gitx.Unreadable) {
		t.Fatal("シンボリックリンクは検査できないものとして扱う")
	}
}

// prepare は、検証候補の複製・署名・作業用リポジトリでのコミットまでを、implement-go と同じ手順で行う。
func prepare(t *testing.T, wt string) (scratch, candidate, commit, parent string, snap map[string]string) {
	t.Helper()
	tmp := t.TempDir()
	candidate = filepath.Join(tmp, "candidate")
	scratch = filepath.Join(tmp, "scratch.git")
	sh := func(script string, env ...string) string {
		cmd := exec.Command("/bin/sh", "-c", script)
		cmd.Dir = wt
		cmd.Env = append(os.Environ(), append(env, "GIT_CONFIG_GLOBAL=/dev/null", "CANDIDATE="+candidate, "SCRATCH="+scratch)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v\n%s", script, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	sh(`mkdir -p "$CANDIDATE" && find . -mindepth 1 -maxdepth 1 ! -name .git -exec sh -c 'cp -R -P -p "$@" "$0"/' "$CANDIDATE" {} +`)
	snap = gitx.SnapshotFiles(candidate)
	parent = sh(`git init -q --bare "$SCRATCH" && mkdir "$SCRATCH/work" && printf '%s\n' "$(git rev-parse --path-format=absolute --git-common-dir)/objects" > "$SCRATCH/objects/info/alternates" && git rev-parse HEAD`)
	commit = sh(`set -e
gitdir=$(git rev-parse --absolute-git-dir)
objects="$(git rev-parse --path-format=absolute --git-common-dir)/objects"
export GIT_DIR="$gitdir" GIT_INDEX_FILE="$SCRATCH/work/index" GIT_ALTERNATE_OBJECT_DIRECTORIES="$objects" GIT_OBJECT_DIRECTORY="$SCRATCH/objects"
cd "$CANDIDATE"
git read-tree HEAD
git add -A
tree=$(git write-tree)
git -c user.name=t -c user.email=t@example.invalid commit-tree "$tree" -p HEAD -m msg`)
	return
}

func TestImportCommit(t *testing.T) {
	wt := enginetest.GitRepo(t, map[string]string{"main.go": "package main\n"})
	enginetest.Write(t, wt, "main.go", "package main\n\nfunc main() {}\n")
	scratch, cand, commit, parent, snap := prepare(t, wt)
	got, errs := gitx.ImportCommit(gitx.ImportOptions{Worktree: wt, Candidate: cand, ExpectSnapshot: snap, Scratch: scratch, Commit: commit, Parent: parent})
	if len(errs) > 0 || got != commit || enginetest.Git(t, wt, "rev-parse", "HEAD") != commit {
		t.Fatalf("取り込まれるべき: %v", errs)
	}
}

func TestImportCommitRejectsDriftAndFilters(t *testing.T) {
	wt := enginetest.GitRepo(t, map[string]string{"main.go": "package main\n"})
	enginetest.Write(t, wt, "main.go", "package main\n// v2\n")
	scratch, cand, commit, parent, snap := prepare(t, wt)
	// 検証後に worktree が書き換えられた
	enginetest.Write(t, wt, "main.go", "package main\n// evil\n")
	if _, errs := gitx.ImportCommit(gitx.ImportOptions{Worktree: wt, Candidate: cand, ExpectSnapshot: snap, Scratch: scratch, Commit: commit, Parent: parent}); len(errs) == 0 {
		t.Fatal("worktree が検証候補と違えば拒否するべき")
	}
	if enginetest.Git(t, wt, "rev-parse", "HEAD") != parent {
		t.Fatal("HEAD を進めてはいけない")
	}

	// Git LFS などのフィルターで変換されるファイル
	wt2 := enginetest.GitRepo(t, map[string]string{".gitattributes": "*.bin filter=fake\n"})
	enginetest.Git(t, wt2, "config", "filter.fake.clean", "tr a b")
	enginetest.Write(t, wt2, "data.bin", "aaaa\n")
	scratch, cand, commit, parent, snap = prepare(t, wt2)
	_, errs := gitx.ImportCommit(gitx.ImportOptions{Worktree: wt2, Candidate: cand, ExpectSnapshot: snap, Scratch: scratch, Commit: commit, Parent: parent})
	if len(errs) == 0 || !strings.Contains(strings.Join(errs, "\n"), "フィルター") {
		t.Fatalf("フィルター対象は内容を照合できないので拒否: %v", errs)
	}
}

func TestImportCommitRejectsNormalizedLineEndings(t *testing.T) {
	wt := enginetest.GitRepo(t, map[string]string{".gitattributes": "*.txt text eol=lf\n"})
	enginetest.Write(t, wt, "a.txt", "line\r\n")
	scratch, cand, commit, parent, snap := prepare(t, wt)
	if _, errs := gitx.ImportCommit(gitx.ImportOptions{Worktree: wt, Candidate: cand, ExpectSnapshot: snap, Scratch: scratch, Commit: commit, Parent: parent}); len(errs) == 0 {
		t.Fatal("検証したバイト列と異なる内容は取り込まない")
	}
}
