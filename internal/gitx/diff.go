// Package gitx は、ワーカー完了時の変更パス検査（allowed_diff_paths）、worktree の .git の改ざん検知、
// 検証済みコミットの取り込みを行う。
//
// ランタイムがサンドボックスの外で Git を動かすと、対象リポジトリの設定（clean フィルター・textconv・フックなど）に
// 従って、ワーカーが書き換えたファイルをホストで実行してしまうおそれがある。そのため変更検査は Git を使わず、
// worktree のファイル内容のハッシュを直接比べる。
package gitx

import (
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"

	"github.com/et8x8/melon/internal/glob"
	"github.com/et8x8/melon/internal/saferead"
)

// TrustedGitEnv は Git のフックと fsmonitor を無効にする環境変数（サンドボックス外で Git を動かすとき）。
// 自動メンテナンス（maintenance.auto）と自動 gc（gc.auto）も無効にする（プロセスグループの外へ切り離して動く処理を起こさないため）。
var TrustedGitEnv = map[string]string{
	"GIT_CONFIG_COUNT":   "4",
	"GIT_CONFIG_KEY_0":   "core.hooksPath",
	"GIT_CONFIG_VALUE_0": "/dev/null",
	"GIT_CONFIG_KEY_1":   "core.fsmonitor",
	"GIT_CONFIG_VALUE_1": "false",
	"GIT_CONFIG_KEY_2":   "maintenance.auto",
	"GIT_CONFIG_VALUE_2": "false",
	"GIT_CONFIG_KEY_3":   "gc.auto",
	"GIT_CONFIG_VALUE_3": "0",
}

// TrustedGitEnvList は TrustedGitEnv を KEY=VALUE の一覧にする。
func TrustedGitEnvList() []string {
	out := make([]string, 0, len(TrustedGitEnv))
	for k, v := range TrustedGitEnv {
		out = append(out, k+"="+v)
	}
	sort.Strings(out)
	return out
}

// Digest はファイル 1 つの署名。
type Digest struct {
	// Sig は実行ビットと内容の sha256（読めなかったときは error:<コード> など）。
	Sig        string
	Executable bool
	// Blob は Git の blob ID（Format を指定したときだけ）。
	Blob string
	// Content は内容（KeepContentUpTo 以下のサイズのときだけ）。
	Content []byte
}

// DigestOptions は ReadDigest のオプション。
type DigestOptions struct {
	// Format は Git の blob ID の形式（sha1 / sha256、空なら求めない）。
	Format          string
	KeepContentUpTo int64
}

// ReadDigest はファイルを 1 回だけ読み、署名と（必要なら）Git の blob ID を同時に求める。
// リンクをたどらずに開き、同じファイル記述子で種類とサイズを確かめてから分割して読む。
func ReadDigest(p string, o DigestOptions) Digest {
	fd, err := syscall.Open(p, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		var errno syscall.Errno
		if errors.As(err, &errno) {
			return Digest{Sig: "error:" + errno.Error()}
		}
		return Digest{Sig: "error:open"}
	}
	f := os.NewFile(uintptr(fd), p)
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return Digest{Sig: "error:stat"}
	}
	if !st.Mode().IsRegular() {
		return Digest{Sig: "special"}
	}
	h := sha256.New()
	var blob hash.Hash
	switch o.Format {
	case "sha1":
		blob = sha1.New()
	case "sha256":
		blob = sha256.New()
	}
	if blob != nil {
		fmt.Fprintf(blob, "blob %d\x00", st.Size())
	}
	keep := o.KeepContentUpTo > 0 && st.Size() <= o.KeepContentUpTo
	var content []byte
	buf := make([]byte, 1024*1024)
	var total int64
	for {
		n, err := f.Read(buf)
		if n > 0 {
			total += int64(n)
			h.Write(buf[:n])
			if blob != nil {
				blob.Write(buf[:n])
			}
			if keep {
				content = append(content, buf[:n]...)
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return Digest{Sig: "error:read"}
		}
	}
	// 読んでいる間にサイズが変わったら、内容が定まらないので署名にしない
	if total != st.Size() {
		return Digest{Sig: "error:changing"}
	}
	exe := st.Mode().Perm()&0o111 != 0
	flag := "-"
	if exe {
		flag = "x"
	}
	d := Digest{Sig: flag + ":" + hex.EncodeToString(h.Sum(nil)), Executable: exe}
	if blob != nil {
		d.Blob = hex.EncodeToString(blob.Sum(nil))
	}
	if keep {
		if content == nil {
			content = []byte{}
		}
		d.Content = content
	}
	return d
}

// EntryKind は走査で見つけた項目の種類。
type EntryKind string

// 走査で見つけた項目の種類。
const (
	KindFile     EntryKind = "file"
	KindSymlink  EntryKind = "symlink"
	KindReplaced EntryKind = "replaced"
	KindError    EntryKind = "error"
)

// WalkWorktree は worktree の全ファイル（.git を除く）を走査し、ファイルごとに visit を呼ぶ。
// シンボリックリンクはたどらず、走査中にディレクトリが差し替えられたら中に入らない。
func WalkWorktree(root string, visit func(rel, abs string, kind EntryKind)) {
	WalkWorktreeSkip(root, nil, visit)
}

// WalkWorktreeSkip は WalkWorktree と同じく走査し、skip が真を返す相対パス（とその配下）は飛ばす。
func WalkWorktreeSkip(root string, skip func(rel string) bool, visit func(rel, abs string, kind EntryKind)) {
	var walk func(rel string)
	walk = func(rel string) {
		abs := filepath.Join(root, rel)
		before, err := os.Lstat(abs)
		if err != nil {
			r := rel
			if r == "" {
				r = "."
			}
			visit(r, abs, KindError)
			return
		}
		if !before.IsDir() {
			visit(rel, abs, KindReplaced)
			return
		}
		entries, err := os.ReadDir(abs)
		if err != nil {
			r := rel
			if r == "" {
				r = "."
			}
			visit(r, abs, KindError)
			return
		}
		after, err := os.Lstat(abs)
		// 列挙の前後で同じディレクトリであることを確かめる（途中でリンクへ差し替えられていないか）
		if err != nil || !after.IsDir() || !os.SameFile(before, after) {
			visit(rel, abs, KindReplaced)
			return
		}
		for _, e := range entries {
			name := e.Name()
			if rel == "" && name == ".git" {
				continue
			}
			r := name
			if rel != "" {
				r = rel + "/" + name
			}
			if skip != nil && skip(r) {
				continue
			}
			p := filepath.Join(root, r)
			switch {
			case e.Type()&os.ModeSymlink != 0:
				visit(r, p, KindSymlink)
			case e.IsDir():
				walk(r)
			default:
				visit(r, p, KindFile)
			}
		}
	}
	walk("")
}

func linkSig(p string) string {
	t, err := os.Readlink(p)
	if err != nil {
		return "symlink:?"
	}
	return "symlink:" + t
}

// SnapshotFiles は worktree の全ファイル（.git を除く）の署名。シンボリックリンクはリンク先の文字列で表し、たどらない。
func SnapshotFiles(root string) map[string]string {
	return SnapshotFilesSkip(root, nil)
}

// SnapshotFilesSkip は SnapshotFiles と同じく署名を取り、skip が真を返す相対パス（とその配下）は除く。
func SnapshotFilesSkip(root string, skip func(rel string) bool) map[string]string {
	out := map[string]string{}
	WalkWorktreeSkip(root, skip, func(rel, abs string, kind EntryKind) {
		switch kind {
		case KindFile:
			out[rel] = ReadDigest(abs, DigestOptions{}).Sig
		case KindSymlink:
			out[rel] = linkSig(abs)
		default:
			out[rel] = string(kind)
		}
	})
	return out
}

// Baseline はワーカー開始時点の worktree の全ファイルの署名。
type Baseline struct {
	Files map[string]string `json:"files"`
}

// CaptureBaseline はワーカー開始時点の基準を記録する。skip が真を返す相対パスは除く。
func CaptureBaseline(dir string, skip func(rel string) bool) Baseline {
	return Baseline{Files: SnapshotFilesSkip(dir, skip)}
}

// ChangedSince は基準以降に追加・変更・削除されたファイル（Git の無視設定に一致するファイルも含む）。skip が真を返す相対パスは除く。
func ChangedSince(dir string, base Baseline, skip func(rel string) bool) []string {
	now := SnapshotFilesSkip(dir, skip)
	all := map[string]bool{}
	for k := range base.Files {
		if skip == nil || !skip(k) {
			all[k] = true
		}
	}
	for k := range now {
		all[k] = true
	}
	var out []string
	for k := range all {
		b, okb := base.Files[k]
		n, okn := now[k]
		if okb != okn || b != n {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// CheckAllowedPaths は変更ファイルが許可 glob のいずれかに一致するか検査し、違反を返す。
func CheckAllowedPaths(changed, allowed []string) []string {
	var violations []string
	for _, f := range changed {
		ok := false
		for _, g := range allowed {
			if glob.Match(g, f) {
				ok = true
				break
			}
		}
		if !ok {
			violations = append(violations, f)
		}
	}
	return violations
}

// Unreadable は Identity の値に含まれていれば、.git の一部を安全に読めなかったことを表す。
const Unreadable = "unreadable:"

// gitFileMaxBytes は .git 配下で同一性の計算に読むファイルの上限。
const gitFileMaxBytes = 16 * 1024 * 1024

// Identity は worktree の .git の同一性を表す値。Git コマンドの実行時に読まれて任意のコマンド実行につながり得るもののうち、
// ワーカーやサンドボックス内のコマンドが書き換え得るもの（worktree の中にあるもの）の内容から作る。
//   - .git がディレクトリ（通常のクローン）: その config・hooks・info など
//   - .git がファイル（git worktree）: ファイルの内容（参照先の gitdir と共通ディレクトリは worktree の外にあり、
//     どのサンドボックスからも読み取り専用なので監視しない）
func Identity(worktree string) string {
	p := filepath.Join(worktree, ".git")
	st, err := os.Lstat(p)
	if err != nil {
		return "none"
	}
	unreadable := ""
	digest := func(dir, name string) string {
		b, err := saferead.ReadBytes(dir, name, gitFileMaxBytes, "")
		if err != nil {
			r := saferead.ReasonOf(err)
			if unreadable == "" {
				unreadable = name + ":" + string(r)
			}
			return Unreadable + string(r)
		}
		s := sha256.Sum256(b)
		return hex.EncodeToString(s[:])
	}
	// リンク先の内容の変化は検出できないので、監視対象のリンクは検査できないものとして扱う（呼び出し側で中止する）
	if st.Mode()&os.ModeSymlink != 0 {
		return "symlink " + Unreadable + ".git:symlink"
	}
	if !st.IsDir() {
		return "file:" + digest(worktree, ".git")
	}
	h := sha256.New()
	var add func(rel string)
	add = func(rel string) {
		f := filepath.Join(p, rel)
		s, err := os.Lstat(f)
		if err != nil {
			// 存在しないのは正当な状態。それ以外の理由で調べられなければ検査できない
			if errors.Is(err, os.ErrNotExist) {
				fmt.Fprintf(h, "%s:none\n", rel)
			} else if unreadable == "" {
				unreadable = rel + ":error"
			}
			return
		}
		switch {
		case s.Mode()&os.ModeSymlink != 0:
			if unreadable == "" {
				unreadable = rel + ":symlink"
			}
		case s.IsDir():
			entries, err := os.ReadDir(f)
			if err != nil {
				if unreadable == "" {
					unreadable = rel + ":error"
				}
				return
			}
			names := make([]string, len(entries))
			for i, e := range entries {
				names[i] = e.Name()
			}
			sort.Strings(names)
			for _, n := range names {
				add(filepath.Join(rel, n))
			}
		default:
			fmt.Fprintf(h, "%s:%s\n", rel, digest(p, rel))
		}
	}
	for _, rel := range []string{"config", "config.worktree", "hooks", "info", "commondir", "gitdir"} {
		add(rel)
	}
	out := "dir:" + hex.EncodeToString(h.Sum(nil))
	if unreadable != "" {
		out += " " + Unreadable + unreadable
	}
	return out
}

// IsGitRepo は dir に .git があるか。
func IsGitRepo(dir string) bool {
	_, err := os.Lstat(filepath.Join(dir, ".git"))
	return err == nil
}

// GitDirsFor は、worktree の .git がファイル（git worktree）なら、読み取りが必要な gitdir と共通ディレクトリを返す。
func GitDirsFor(worktree string) []string {
	dotGit := filepath.Join(worktree, ".git")
	st, err := os.Lstat(dotGit)
	if err != nil || st.IsDir() || !st.Mode().IsRegular() {
		return nil
	}
	data, err := saferead.ReadBytes(worktree, ".git", 64*1024, "")
	if err != nil {
		return nil
	}
	var gitdir string
	for _, l := range strings.Split(string(data), "\n") {
		l = strings.TrimSpace(l)
		if strings.HasPrefix(l, "gitdir:") {
			gitdir = strings.TrimSpace(strings.TrimPrefix(l, "gitdir:"))
			break
		}
	}
	if gitdir == "" {
		return nil
	}
	if !filepath.IsAbs(gitdir) {
		gitdir = filepath.Join(worktree, gitdir)
	}
	gitdir = filepath.Clean(gitdir)
	out := []string{gitdir}
	if b, err := saferead.ReadBytes(gitdir, "commondir", 64*1024, ""); err == nil {
		c := strings.TrimSpace(string(b))
		if !filepath.IsAbs(c) {
			c = filepath.Join(gitdir, c)
		}
		out = append(out, filepath.Clean(c))
	}
	return out
}
