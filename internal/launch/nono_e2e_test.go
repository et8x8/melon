package launch_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/et8x8/melon/internal/config"
	"github.com/et8x8/melon/internal/defs"
	"github.com/et8x8/melon/internal/engine/enginetest"
	"github.com/et8x8/melon/internal/launch"
)

// fakeCLI はワーカーの CLI の代わりに、サンドボックス内で Orca との通信・禁止コマンド・パスの制限を確かめて結果を書き出す。
const fakeCLI = `#!/bin/sh
out="$PWD/e2e-result.txt"
{
  orca agent list >/dev/null 2>&1 && echo ORCA_OK || echo orca_failed
  git push origin HEAD >/dev/null 2>&1; echo "push_rc=$?"
  (cat "$YESAND_E2E_SECRET" >/dev/null 2>&1 && echo SECRET_READ) || echo secret_denied
  (cat "$ORCA_USER_DATA_PATH/orca-e2ee-keypair.json" >/dev/null 2>&1 && echo ORCA_KEY_READ) || echo orca_key_denied
  [ -z "$MY_SECRET_TOKEN" ] && echo token_not_passed || echo TOKEN_PASSED
} > "$out" 2>&1
`

// TestRealNonoWorkerLaunch は、BuildPlan が作るワーカー起動のシェルコマンド（env -i・PATH shim・nono run）を実 nono で実行し、
// サンドボックス内から Orca と通信でき、禁止コマンド・許可外のパス・Orca の鍵ファイル・ホストの秘密の環境変数が遮断されることを確かめる。
// 実際の Orca に接続するため、YESAND_REAL_ORCA=1 のときだけ実行する。
func TestRealNonoWorkerLaunch(t *testing.T) {
	if os.Getenv("YESAND_REAL_ORCA") != "1" {
		t.Skip("YESAND_REAL_ORCA=1 のときだけ実行します")
	}
	if _, err := exec.LookPath("nono"); err != nil {
		t.Skip("nono がありません")
	}
	ud := os.Getenv("ORCA_USER_DATA_PATH")
	orcaBin := filepath.Join(ud, "cli", "bin")
	if ud == "" || !launch.CommandExists(filepath.Join(orcaBin, "orca"), nil) {
		t.Skip("Orca の CLI がありません")
	}
	// nono の既定のグループは /tmp への書き込みを許可するため、許可外のパスは /tmp の外に置く
	cache, err := os.UserCacheDir()
	if err != nil {
		t.Skip(err)
	}
	base, err := os.MkdirTemp(cache, "yesand-nono-e2e-")
	if err != nil {
		t.Skip(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	base, _ = filepath.EvalSymlinks(base)
	secret := filepath.Join(base, "secret.txt")
	binDir := filepath.Join(base, "bin")
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secret, []byte("s"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "fake-claude"), []byte(fakeCLI), 0o700); err != nil {
		t.Fatal(err)
	}

	dir := enginetest.DefDir(t, map[string]string{"workers/e2e.yaml": "---\nid: e2e\nkind: worker\ndescription: x\n---\n" +
		"agent: { cli: claude }\nsandbox:\n  read_allow: [\"${WORKTREE}\", \"" + binDir + "\"]\n  write_allow: [\"${WORKTREE}\"]\n" +
		"command_policy: { deny_commands: [\"git push\"] }\nallowed_diff_paths: [\"**\"]\n"})
	cfgPath := filepath.Join(dir, "config.yaml")
	b, _ := os.ReadFile(cfgPath)
	s := strings.Replace(string(b), "    command: claude\n", "    command: "+filepath.Join(binDir, "fake-claude")+"\n", 1)
	if err := os.WriteFile(cfgPath, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
	repo, err := defs.OpenRepo(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()
	cfg, err := config.Load(repo.Root())
	if err != nil {
		t.Fatal(err)
	}
	w, err := repo.Worker("e2e")
	if err != nil {
		t.Fatal(err)
	}
	wt := enginetest.GitRepo(t, map[string]string{"main.go": "package main\n"})
	home := filepath.Join(base, "home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	var environ []string
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "HOME=") || strings.HasPrefix(kv, "PATH=") {
			continue
		}
		environ = append(environ, kv)
	}
	// 利用者の CLI の認証情報を複製しないよう、HOME は空のディレクトリにする
	environ = append(environ, "HOME="+home, "PATH="+orcaBin+":"+os.Getenv("PATH"), "MY_SECRET_TOKEN=s3cr3t", "YESAND_E2E_SECRET="+secret)
	runDir := filepath.Join(dir, ".state", "runs", "r")
	plan, err := launch.BuildPlan(launch.Input{Repo: repo, Config: cfg, Worker: w, TaskPrompt: "x", Worktree: wt,
		OutputDir: filepath.Join(runDir, "out"), WorkDir: filepath.Join(runDir, "launch"), RunStateDir: runDir, ProtectedDir: filepath.Join(dir, ".state"), Environ: environ})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(plan.ShellCommand, "--allow-unix-socket") || strings.Contains(plan.ShellCommand, "--allow-unix-socket-dir") {
		t.Fatalf("Orca のソケットを個別に許可するべき: %s", plan.ShellCommand)
	}
	// YESAND_E2E_SECRET は fake CLI に秘密ファイルの場所を伝えるためだけに渡す（env -i の後ろに足す）
	shell := strings.Replace(plan.ShellCommand, "exec /usr/bin/env -i", "exec /usr/bin/env -i YESAND_E2E_SECRET="+secret, 1)
	cmd := exec.Command("/bin/sh", "-c", shell)
	cmd.Env = environ
	cmd.Dir = base
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("ワーカーの起動コマンドが失敗しました: %v\n%s", err, out)
	}
	res, err := os.ReadFile(filepath.Join(wt, "e2e-result.txt"))
	if err != nil {
		t.Fatalf("結果がありません（worktree に書き込めていない）: %v", err)
	}
	got := string(res)
	for _, want := range []string{"ORCA_OK", "push_rc=126", "secret_denied", "orca_key_denied", "token_not_passed"} {
		if !strings.Contains(got, want) {
			t.Errorf("%s が結果にありません:\n%s", want, got)
		}
	}
}
