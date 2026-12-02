package launch

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestShimBlocksDeniedCommands(t *testing.T) {
	dir := t.TempDir()
	s, err := BuildShims([]string{"git push", "rm -rf", "git reset --hard"}, filepath.Join(dir, "shims"))
	if err != nil {
		t.Fatal(err)
	}
	if s.Env["GIT_CONFIG_KEY_0"] != "url."+PushDeniedScheme+".pushInsteadOf" {
		t.Fatalf("Git 設定でも push を止めるべき: %v", s.Env)
	}
	run := func(args ...string) int {
		cmd := exec.Command(args[0], args[1:]...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "PATH="+s.Dir+":"+os.Getenv("PATH"))
		err := cmd.Run()
		if ee, ok := err.(*exec.ExitError); ok {
			return ee.ExitCode()
		}
		return 0
	}
	for _, c := range [][]string{{"git", "push"}, {"git", "-C", ".", "push", "origin"}, {"rm", "-r", "-f", "x"}, {"rm", "--recursive", "--force", "x"}, {"rm", "-Rf", "x"}, {"git", "reset", "--hard"}} {
		if code := run(append([]string{filepath.Join(s.Dir, c[0])}, c[1:]...)...); code != 126 {
			t.Errorf("%v は禁止されるべき（終了コード %d）", c, code)
		}
	}
	if code := run(filepath.Join(s.Dir, "git"), "--version"); code != 0 {
		t.Errorf("禁止されていないサブコマンドは通すべき（終了コード %d）", code)
	}
}

func TestDenyCommandsRejectsShellMetacharacters(t *testing.T) {
	if _, err := ParseDenyCommands([]string{"git push;rm"}); err == nil {
		t.Fatal("シェルの記号を含むルールは拒否するべき")
	}
}

func TestNonoProfileKeepsWorktreeReadOnly(t *testing.T) {
	wt := filepath.Join(t.TempDir(), "wt")
	_ = os.MkdirAll(wt, 0o755)
	var warnings []string
	p := BuildNonoProfile(NonoProfileInput{Name: "x", Read: []string{wt}, Write: []string{filepath.Dir(wt)}, Worktree: wt, Warnings: &warnings})
	if p["workdir"].(map[string]any)["access"] != "read" || len(p["filesystem"].(map[string]any)["allow"].([]string)) != 0 {
		t.Fatalf("worktree を含む書き込み許可は除外するべき: %v", p)
	}
	if p["network"].(map[string]any)["block"] != true || !strings.Contains(strings.Join(warnings, ""), "worktree を含む") {
		t.Fatalf("通信先がなければ遮断: %v %v", p, warnings)
	}
}

func TestExpandPathTemplate(t *testing.T) {
	vars := map[string]string{"HOME": "/h", "A": "/a"}
	if v, ok := ExpandPathTemplate("${A}/x", vars); !ok || v != "/a/x" {
		t.Fatal(v)
	}
	if v, ok := ExpandPathTemplate("${B:-${A}/d}", vars); !ok || v != "/a/d" {
		t.Fatal(v)
	}
	if _, ok := ExpandPathTemplate("${B}/x", vars); ok {
		t.Fatal("未定義の変数は除外するべき")
	}
	if v, _ := ExpandPathTemplate("~/.c", vars); v != "/h/.c" {
		t.Fatal(v)
	}
}

func TestMinimalEnvDropsSecrets(t *testing.T) {
	m := MinimalEnv([]string{"PATH=/bin", "GITHUB_TOKEN=x", "GOPATH=/g", "ANTHROPIC_API_KEY=k", "ORCA_TERMINAL_HANDLE=h"})
	if m["PATH"] != "/bin" || m["GOPATH"] != "/g" || len(m) != 2 {
		t.Fatalf("%v", m)
	}
}

func TestMinimalEnvDropsCredentialURLs(t *testing.T) {
	m := MinimalEnv([]string{"GOPROXY=https://user:pw@proxy.example", "GOOGLE_PROJECT=x", "GOFLAGS=-mod=mod"})
	if _, ok := m["GOPROXY"]; ok || m["GOOGLE_PROJECT"] != "" || m["GOFLAGS"] != "-mod=mod" {
		t.Fatalf("%v", m)
	}
}

func TestWritesWorktreeTreatsExtendsAsWritable(t *testing.T) {
	wt := t.TempDir()
	if !writesWorktree(map[string]any{"workdir": map[string]any{"access": "read"}, "extends": "x"}, wt) {
		t.Fatal("継承するプロファイルがあれば書き込めるものとして扱う")
	}
	st := filepath.Join(wt, ".state")
	run := filepath.Join(st, "runs", "r")
	for _, bad := range []string{wt, st, run, filepath.Join(st, "runs", "other", "go"), filepath.Join(run, "definition-snapshot"), filepath.Join(run, "state.json"), filepath.Join(run, "sessions", "x")} {
		if err := CheckProtected([]string{bad}, st, run); err == nil {
			t.Errorf("%s への書き込みは拒否するべき", bad)
		}
	}
	if err := CheckProtected([]string{filepath.Join(run, "go", "cache"), filepath.Join(wt, "src")}, st, run); err != nil {
		t.Fatalf("この実行のキャッシュと、状態ディレクトリの外は許可: %v", err)
	}
}
