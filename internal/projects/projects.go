// Package projects は対象プロジェクト（外部 Git リポジトリ）の参照を行う。
// 対象プロジェクトの一覧は Orca に登録された Git リポジトリ（orca repo list）から取得し、
// プロジェクトごとの要約はローカルの要約インデックス（.state/projects-index/、Git 管理しない）に保存する。
package projects

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/et8x8/melon/internal/gitx"
	"github.com/et8x8/melon/internal/orca"
)

// ControlID は運用定義ディレクトリ自身を作業対象にする予約 ID（キュレーションなど）。
const ControlID = "control"

// Repo は Orca に登録された Git リポジトリ（対象プロジェクト）。
type Repo struct {
	// ID は Orca のリポジトリ ID（UUID）。
	ID           string `json:"repo_id"`
	DisplayName  string `json:"display_name"`
	CanonicalKey string `json:"canonical_key"`
	Path         string `json:"path"`
}

// gitTimeout は対象リポジトリで動かす git 1 回の期限。
const gitTimeout = 30 * time.Second

// ListRepos は Orca に登録されたリポジトリのうち Git リポジトリ（kind が git）を返す（表示名順）。
func ListRepos(c *orca.Client) ([]Repo, error) {
	r, err := c.Call([]string{"repo", "list"}, orca.CallOptions{})
	if err != nil {
		return nil, err
	}
	res, _ := r["result"].(map[string]any)
	list, ok := res["repos"].([]any)
	if !ok {
		return nil, &orca.Error{Msg: "orca repo list の応答に result.repos がありません", Receipt: r}
	}
	var out []Repo
	for _, e := range list {
		m, _ := e.(map[string]any)
		if kind, _ := m["kind"].(string); kind != "git" {
			continue
		}
		id, _ := m["id"].(string)
		p, _ := m["path"].(string)
		if id == "" || p == "" || !filepath.IsAbs(p) {
			continue
		}
		rp := Repo{ID: id, Path: filepath.Clean(p)}
		rp.DisplayName, _ = m["displayName"].(string)
		if ident, ok := m["gitRemoteIdentity"].(map[string]any); ok {
			rp.CanonicalKey, _ = ident["canonicalKey"].(string)
		}
		out = append(out, rp)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].DisplayName != out[j].DisplayName {
			return out[i].DisplayName < out[j].DisplayName
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

// IsControlDir は p が運用定義ディレクトリ root 自身か（シンボリックリンクを解決して比べる）。
func IsControlDir(root, p string) bool {
	real := func(x string) string {
		if r, err := filepath.EvalSymlinks(x); err == nil {
			return r
		}
		return filepath.Clean(x)
	}
	return real(root) == real(p)
}

// External は運用定義ディレクトリ自身を除いたリポジトリ（対象プロジェクト）を返す。
func External(root string, repos []Repo) []Repo {
	var out []Repo
	for _, r := range repos {
		if !IsControlDir(root, r.Path) {
			out = append(out, r)
		}
	}
	return out
}

// Resolve はプロジェクト指定（Orca のリポジトリ ID・canonicalKey・displayName のいずれか）をリポジトリに解決する。
// ID → canonicalKey → displayName の順に完全一致で探し、最初に一致した種類で 1 件に決まらなければ候補を示してエラーにする。
// 予約 ID control は呼び出し側で扱う。運用定義ディレクトリ自身に一致したときは control を使うようエラーにする。
func Resolve(root string, repos []Repo, spec string) (Repo, error) {
	if spec == "" {
		return Repo{}, fmt.Errorf("対象プロジェクトが指定されていません")
	}
	keys := []struct {
		name string
		get  func(Repo) string
	}{
		{"ID", func(r Repo) string { return r.ID }},
		{"canonicalKey", func(r Repo) string { return r.CanonicalKey }},
		{"displayName", func(r Repo) string { return r.DisplayName }},
	}
	for _, k := range keys {
		var hit []Repo
		for _, r := range repos {
			if v := k.get(r); v != "" && v == spec {
				hit = append(hit, r)
			}
		}
		if len(hit) == 0 {
			continue
		}
		if len(hit) > 1 {
			return Repo{}, fmt.Errorf("対象プロジェクト %q に一致する Orca のリポジトリ（%s）が複数あり、1 つに決まりません。ID か canonicalKey で指定してください:\n%s", spec, k.name, candidates(hit))
		}
		if IsControlDir(root, hit[0].Path) {
			return Repo{}, fmt.Errorf("対象プロジェクト %q は運用定義ディレクトリ自身です。予約 ID %s を使ってください", spec, ControlID)
		}
		return hit[0], nil
	}
	known := candidates(External(root, repos))
	if known == "" {
		known = "  （Orca に Git リポジトリが登録されていません）"
	}
	return Repo{}, fmt.Errorf("対象プロジェクト %q が Orca に登録されていません。Orca でリポジトリを追加するか、次のいずれかを指定してください（yesand projects list で確認できます）:\n%s", spec, known)
}

func candidates(rs []Repo) string {
	var b strings.Builder
	for _, r := range rs {
		key := r.CanonicalKey
		if key == "" {
			key = "-"
		}
		fmt.Fprintf(&b, "  %s  canonicalKey=%s  id=%s  path=%s\n", Display(r.DisplayName), Display(key), Display(r.ID), Display(r.Path))
	}
	return strings.TrimRight(b.String(), "\n")
}

// Display は端末に表示する文字列の制御文字（改行・エスケープシーケンス・双方向制御文字など）を \xNN / \uNNNN の形で見える文字にする。
// Orca や対象リポジトリに由来する文字列で、表示が改変されないようにする。
func Display(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == utf8.RuneError:
			b.WriteString("\\uFFFD")
		case r < 0x80 && unicode.IsControl(r):
			fmt.Fprintf(&b, "\\x%02x", r)
		case unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) || r == 0x2028 || r == 0x2029:
			fmt.Fprintf(&b, "\\u%04x", r)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func git(dir string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()
	// フック・fsmonitor・自動メンテナンスを無効にして動かす（gitx.TrustedGitEnv）
	out, err := gitx.GitContext(ctx, dir, args, nil)
	return strings.TrimSpace(string(out)), err
}

// DefaultBranch は worktree を作るときの基点ブランチを、対象リポジトリから決める。
// origin/HEAD が指すブランチ（リモート名の接頭辞を除く）→ 現在のブランチ → main の順。
func DefaultBranch(path string) string {
	if ref, err := git(path, "symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD"); err == nil {
		if i := strings.IndexByte(ref, '/'); i > 0 && i < len(ref)-1 {
			return ref[i+1:]
		}
	}
	if b, err := git(path, "symbolic-ref", "--quiet", "--short", "HEAD"); err == nil && b != "" {
		return b
	}
	return "main"
}

// SameRepository は、作業ディレクトリ dir が対象リポジトリ repo と同じ Git リポジトリ（同じ共通ディレクトリ）に属するか。
// リンクされた worktree（git worktree）も同じリポジトリと判定する。判定できなければ false。
func SameRepository(dir, repo string) bool {
	common := func(p string) string {
		c, err := git(p, "rev-parse", "--path-format=absolute", "--git-common-dir")
		if err != nil || c == "" {
			return ""
		}
		if r, err := filepath.EvalSymlinks(c); err == nil {
			return r
		}
		return filepath.Clean(c)
	}
	a := common(dir)
	return a != "" && a == common(repo)
}

// Head は対象リポジトリの現在の HEAD のコミット SHA を返す（取得できなければ空文字）。
func Head(path string) string {
	h, err := git(path, "rev-parse", "--verify", "--quiet", "HEAD^{commit}")
	if err != nil {
		return ""
	}
	return h
}
