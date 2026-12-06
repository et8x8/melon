package enginetest

import (
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/et8x8/melon/templates"
)

// fakeNono は引数を記録し、`--` より後のコマンドをそのまま実行する偽の nono。
const fakeNono = `#!/bin/sh
printf '%s\n' "$@" >> "$0.log"
printf '%s\n' "---" >> "$0.log"
env >> "$0.env"
while [ "$#" -gt 0 ]; do
  if [ "$1" = "--" ]; then shift; exec "$@"; fi
  shift
done
exit 99
`

// FakeBin は偽の nono（と追加の偽コマンド）を置いたディレクトリを作り、そのディレクトリを返す。
func FakeBin(t *testing.T, extra map[string]string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "bin")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{"nono": fakeNono}
	for k, v := range extra {
		files[k] = v
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// Environ は PATH の先頭に dir を足した環境変数を返す。
func Environ(dir string) []string {
	var out []string
	for _, kv := range os.Environ() {
		// 実際の Orca のユーザーデータを読まないよう、FakeOrcaUserData で用意したものを使う
		if strings.HasPrefix(kv, "ORCA_USER_DATA_PATH=") {
			continue
		}
		if strings.HasPrefix(kv, "PATH=") {
			out = append(out, "PATH="+dir+":"+strings.TrimPrefix(kv, "PATH="))
			continue
		}
		out = append(out, kv)
	}
	return out
}

// DefDir は雛形の config.yaml と prompts/ を持つ運用定義ディレクトリを作り、files（相対パス → 内容）を書き足す。
func DefDir(t *testing.T, files map[string]string) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := templates.Init.ReadFile(templates.InitRoot + "/config.yaml")
	if err != nil {
		t.Fatal(err)
	}
	write(t, dir, "config.yaml", string(cfg))
	entries, _ := templates.Init.ReadDir(templates.InitRoot + "/prompts")
	for _, e := range entries {
		b, _ := templates.Init.ReadFile(templates.InitRoot + "/prompts/" + e.Name())
		write(t, dir, "prompts/"+e.Name(), string(b))
	}
	for rel, body := range files {
		write(t, dir, rel, body)
	}
	return dir
}

func write(t *testing.T, dir, rel, body string) {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// Write は dir に相対パスでファイルを書く。
func Write(t *testing.T, dir, rel, body string) { write(t, dir, rel, body) }

// GitRepo は 1 コミットを持つ Git リポジトリを作って返す。
func GitRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for rel, body := range files {
		write(t, dir, rel, body)
	}
	Git(t, dir, "init", "-q", "-b", "main")
	Git(t, dir, "add", "-A")
	Git(t, dir, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "-m", "init", "--allow-empty")
	return dir
}

// Git は git を実行して標準出力を返す（失敗したらテストを止める）。
func Git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// FakeOrcaUserData は、Orca のユーザーデータディレクトリの代わりに、制御ソケット（実際に待ち受ける unix ソケット）と
// それを記した orca-runtime.json を持つディレクトリを作り、そのパスを返す（環境変数 ORCA_USER_DATA_PATH に使う）。
func FakeOrcaUserData(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "orca-ud-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	dir, _ = filepath.EvalSymlinks(dir)
	sock := filepath.Join(dir, "o-test.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	b, _ := json.Marshal(map[string]any{"transports": []map[string]string{{"kind": "unix", "endpoint": sock}, {"kind": "websocket", "endpoint": "ws://127.0.0.1:1"}}})
	if err := os.WriteFile(filepath.Join(dir, "orca-runtime.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}
