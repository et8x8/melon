package launch

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/et8x8/melon/internal/config"
	"github.com/et8x8/melon/internal/defs"
	"github.com/et8x8/melon/templates"
)

// realNonoDir は実 nono を使うテスト用のディレクトリを作る。nono の既定のグループが /tmp への書き込みを許可するため、
// /tmp の外（ユーザーのキャッシュディレクトリ）に作る。nono がない、またはカーネルサンドボックスが使えない環境では skip する。
func realNonoDir(t *testing.T) (nono, base string) {
	t.Helper()
	if os.Getenv("YESAND_SKIP_REAL_NONO") != "" {
		t.Skip("YESAND_SKIP_REAL_NONO が設定されています")
	}
	nono, err := exec.LookPath("nono")
	if err != nil {
		t.Skip("nono がありません")
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		t.Skip("キャッシュディレクトリがありません")
	}
	if err := os.MkdirAll(cache, 0o700); err != nil {
		t.Skip(err)
	}
	base, err = os.MkdirTemp(cache, "yesand-nono-test-")
	if err != nil {
		t.Skip(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	base, _ = filepath.EvalSymlinks(base)
	// サンドボックスを適用できるか（Landlock などが使えるか）を確かめる
	probe := filepath.Join(base, "probe.json")
	if err := writeJSON(probe, map[string]any{"meta": map[string]any{"name": "probe"}, "workdir": map[string]any{"access": "read"}, "network": map[string]any{"block": true}}); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(nono, "run", "--silent", "--allow-cwd", "--profile", probe, "--workdir", base, "--", "/bin/sh", "-c", "true")
	cmd.Dir = base
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("この環境では nono のサンドボックスを適用できません: %v %s", err, out)
	}
	return nono, base
}

// runIn は argv をサンドボックスで実行し、標準出力と標準エラーをまとめて返す。
func runIn(t *testing.T, dir string, env map[string]string, argv ...string) string {
	t.Helper()
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = dir
	cmd.Env = []string{"PATH=/usr/local/bin:/usr/bin:/bin", "HOME=" + os.Getenv("HOME")}
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	out, _ := cmd.CombinedOutput()
	return string(out)
}

// TestRealNonoCommandSandbox は、command ステップのサンドボックス（既定は worktree の読み書きのみ・通信遮断）が
// 実 nono で起動でき、許可外のパスの読み書きと通信を遮断することを確かめる。
func TestRealNonoCommandSandbox(t *testing.T) {
	nono, base := realNonoDir(t)
	wt := filepath.Join(base, "wt")
	outside := filepath.Join(base, "outside")
	for _, d := range []string{wt, outside} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(outside, "secret"), []byte("s"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{}
	cfg.Nono.Command = nono
	var warnings []string
	sb, err := BuildCommandSandbox(cfg, defs.CommandSandbox{}, wt, wt, filepath.Join(base, "work"), &warnings, nil, "", "", []string{"PATH=" + filepath.Dir(nono) + ":/usr/bin:/bin"})
	if err != nil {
		t.Fatal(err)
	}
	script := `
echo ok > in-worktree && echo WT_WRITE_OK
(cat ../outside/secret >/dev/null 2>&1 && echo OUTSIDE_READ) || echo outside_read_denied
(echo x > ../outside/new 2>/dev/null && echo OUTSIDE_WRITE) || echo outside_write_denied
`
	// エンジンと同じく、作業ディレクトリ（cwd）で起動する
	out := runIn(t, wt, sb.Env, append(append([]string(nil), sb.Prefix...), "/bin/sh", "-c", script)...)
	for _, want := range []string{"WT_WRITE_OK", "outside_read_denied", "outside_write_denied"} {
		if !strings.Contains(out, want) {
			t.Errorf("%s が出力にありません:\n%s", want, out)
		}
	}
	for _, bad := range []string{"OUTSIDE_READ", "OUTSIDE_WRITE"} {
		if strings.Contains(out, bad) {
			t.Errorf("サンドボックスで遮断されるべき操作が成功しました（%s）:\n%s", bad, out)
		}
	}
}

// TestRealNonoReadOnlyWorktree は、worktree を明示的に許可しない読み取り専用の設定（workdir.access: read だけで worktree を許可する）でも
// 実 nono で起動でき（--allow-cwd がないと起動を拒否される）、worktree が読み取り専用のままであることを確かめる。
func TestRealNonoReadOnlyWorktree(t *testing.T) {
	nono, base := realNonoDir(t)
	wt := filepath.Join(base, "wt")
	out := filepath.Join(base, "out")
	for _, d := range []string{wt, out} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	cfg := &config.Config{}
	cfg.Nono.Command = nono
	var warnings []string
	sb, err := BuildCommandSandbox(cfg, defs.CommandSandbox{WriteAllow: []string{out}, WriteAllowSet: true}, wt, wt, filepath.Join(base, "work"), &warnings, nil, "", "", []string{"PATH=" + filepath.Dir(nono) + ":/usr/bin:/bin"})
	if err != nil {
		t.Fatal(err)
	}
	script := `
(echo x > in-worktree 2>/dev/null && echo WT_WRITE) || echo wt_write_denied
ls >/dev/null && echo wt_read_ok
echo x > ../out/result && echo OUT_WRITE_OK
`
	got := runIn(t, wt, sb.Env, append(append([]string(nil), sb.Prefix...), "/bin/sh", "-c", script)...)
	for _, want := range []string{"wt_write_denied", "wt_read_ok", "OUT_WRITE_OK"} {
		if !strings.Contains(got, want) {
			t.Errorf("%s が出力にありません:\n%s", want, got)
		}
	}
	if strings.Contains(got, "WT_WRITE\n") {
		t.Errorf("読み取り専用の worktree に書き込めました:\n%s", got)
	}
}

// TestRealNonoOrcaSocket は、雛形の config.yaml の設定（OS 別の orca.sandbox_read_paths・orca.runtime_file）で
// 実 nono 内から実際の Orca と通信でき、Orca のユーザーデータディレクトリの鍵ファイルは読めないことを確かめる。
// 実際の Orca に接続するため、YESAND_REAL_ORCA=1 のときだけ実行する。
func TestRealNonoOrcaSocket(t *testing.T) {
	if os.Getenv("YESAND_REAL_ORCA") != "1" {
		t.Skip("YESAND_REAL_ORCA=1 のときだけ実行します")
	}
	nono, base := realNonoDir(t)
	ud := os.Getenv("ORCA_USER_DATA_PATH")
	orca := filepath.Join(ud, "cli", "bin", "orca")
	if ud == "" || !CommandExists(orca, nil) {
		t.Skip("Orca の CLI がありません")
	}
	data, err := templates.Init.ReadFile(templates.InitRoot + "/config.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	vars := envMap(os.Environ())
	var warnings []string
	read := ExpandPaths(cfg.OrcaSandboxReadPaths(), vars, "orca.sandbox_read_paths", &warnings)
	if len(read) == 0 {
		t.Skip("この OS の orca.sandbox_read_paths がありません")
	}
	rf, ok := ExpandPathTemplate(cfg.Orca.RuntimeFile, vars)
	if !ok {
		t.Fatal("orca.runtime_file を展開できません")
	}
	socks, err := OrcaSockets(rf)
	if err != nil {
		t.Fatal(err)
	}
	wt := filepath.Join(base, "wt")
	if err := os.MkdirAll(wt, 0o700); err != nil {
		t.Fatal(err)
	}
	profile := BuildNonoProfile(NonoProfileInput{Name: "orca", Read: read, Write: []string{wt}, Worktree: wt, Warnings: &warnings})
	pp := filepath.Join(base, "profile.json")
	if err := writeJSON(pp, profile); err != nil {
		t.Fatal(err)
	}
	argv := []string{nono, "run", "--silent", "--allow-cwd", "--profile", pp, "--workdir", wt}
	for _, s := range socks {
		argv = append(argv, "--allow-unix-socket", s)
	}
	// 鍵ファイルなど、許可していないユーザーデータディレクトリ内のファイルを読めないこと（中身は表示しない）
	// 一覧はサンドボックスの外で作る（サンドボックス内ではディレクトリの一覧も読めない）
	var files []string
	entries, _ := os.ReadDir(ud)
	for _, en := range entries {
		if en.Type().IsRegular() && en.Name() != "orca-runtime.json" {
			files = append(files, filepath.Join(ud, en.Name()))
		}
	}
	if len(files) == 0 {
		t.Fatal("確かめるファイルがありません")
	}
	script := `orca="$1"; shift
"$orca" agent list >/dev/null 2>&1 && echo ORCA_OK || echo orca_failed
n=0; for f in "$@"; do if cat "$f" >/dev/null 2>&1; then echo "READABLE $(basename "$f")"; fi; n=$((n+1)); done; echo "checked=$n"`
	argv = append(append(argv, "--", "/bin/sh", "-c", script, "sh", orca), files...)
	got := runIn(t, wt, map[string]string{"ORCA_USER_DATA_PATH": ud}, argv...)
	if !strings.Contains(got, "ORCA_OK") {
		t.Errorf("サンドボックス内から Orca と通信できるべき:\n%s", got)
	}
	if strings.Contains(got, "READABLE") || strings.Contains(got, "checked=0") {
		t.Errorf("Orca のユーザーデータディレクトリ内のファイルは読めないべき:\n%s", got)
	}
}

// TestRealNonoCommandSandboxBlocksNetwork は、通信先を許可しない command のサンドボックスが通信を遮断することを、
// テスト内のローカルサーバーへの接続で確かめる（同じクライアントでサンドボックスの外からは接続できることを先に確かめ、
// サーバーが要求を受け取らなかったことで判定する）。
func TestRealNonoCommandSandboxBlocksNetwork(t *testing.T) {
	nono, base := realNonoDir(t)
	curl, err := exec.LookPath("curl")
	if err != nil {
		t.Skip("curl がありません")
	}
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = io.WriteString(w, "ok")
	}))
	defer srv.Close()
	fetch := func(prefix []string) error {
		argv := append(append([]string(nil), prefix...), curl, "-s", "-f", "-m", "5", "-o", "/dev/null", "--noproxy", "*", srv.URL)
		cmd := exec.Command(argv[0], argv[1:]...)
		cmd.Dir = base
		return cmd.Run()
	}
	if err := fetch(nil); err != nil || hits.Load() != 1 {
		t.Fatalf("サンドボックスの外からはローカルサーバーに接続できるべき: %v（受信 %d 件）", err, hits.Load())
	}
	wt := filepath.Join(base, "wt")
	if err := os.MkdirAll(wt, 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{}
	cfg.Nono.Command = nono
	var warnings []string
	sb, err := BuildCommandSandbox(cfg, defs.CommandSandbox{ReadAllow: []string{filepath.Dir(curl)}}, wt, wt, filepath.Join(base, "work"), &warnings, nil, "", "", []string{"PATH=" + filepath.Dir(nono) + ":/usr/bin:/bin"})
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(sb.Prefix[0], append(append([]string(nil), sb.Prefix[1:]...), curl, "-s", "-f", "-m", "5", "-o", "/dev/null", "--noproxy", "*", srv.URL)...)
	cmd.Dir = wt
	if err := cmd.Run(); err == nil || hits.Load() != 1 {
		t.Fatalf("サンドボックス内からの通信は遮断されるべき: %v（受信 %d 件）", err, hits.Load())
	}
	// 遮断の確認がサンドボックスの起動失敗によるものでないことを確かめる（同じ設定で通信以外は動く）
	ok := exec.Command(sb.Prefix[0], append(append([]string(nil), sb.Prefix[1:]...), curl, "--version")...)
	ok.Dir = wt
	if out, err := ok.CombinedOutput(); err != nil {
		t.Fatalf("同じサンドボックスで curl 自体は起動できるべき: %v %s", err, out)
	}
}
