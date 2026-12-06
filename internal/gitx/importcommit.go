package gitx

import (
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
)

var oidRE = regexp.MustCompile(`^[0-9a-f]{40}(?:[0-9a-f]{24})?$`)
var parentRE = regexp.MustCompile(`(?m)^parent ([0-9a-f]+)$`)

// Git はフックと fsmonitor を無効にして git を実行し、標準出力を返す。
// 呼び出し元と同じプロセスグループで動かす（command ステップから呼ばれる internal import-commit では、
// ステップのコマンドのプロセスグループの停止確認に、ここで起動した git も含まれるようにする）。
func Git(dir string, args []string, extraEnv map[string]string) ([]byte, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	env := append(os.Environ(), TrustedGitEnvList()...)
	for k, v := range extraEnv {
		env = append(env, k+"="+v)
	}
	cmd.Env = env
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return out, fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

// GitContext は ctx が終わったら git を止める Git。自分のプロセスグループで動かし、終了後にグループ全体が消えたことを確かめる
// （ランタイム自身がホスト側で動かす Git に使う）。
func GitContext(ctx context.Context, dir string, args []string, extraEnv map[string]string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	// 自分のプロセスグループで動かし、キャンセル時はグループごと止める。入出力の待ちにも上限を設ける
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second

	env := append(os.Environ(), TrustedGitEnvList()...)
	for k, v := range extraEnv {
		env = append(env, k+"="+v)
	}
	cmd.Env = env
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	// 終わった後に同じグループに残ったプロセス（補助プロセスなど）も止め、グループ全体が消えたことを確かめる
	if cmd.Process != nil && !stopProcessGroup(cmd.Process.Pid) {
		return out, &LingeringError{Args: args}
	}
	if err != nil {
		return out, fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

// LingeringError は、git の終了後に、そのプロセスグループのプロセスを停止できたことを確認できなかったこと。
type LingeringError struct{ Args []string }

func (e *LingeringError) Error() string {
	return fmt.Sprintf("git %s の終了後に、そのプロセスグループのプロセスを停止できたことを確認できません", strings.Join(e.Args, " "))
}

// stopProcessGroup はプロセスグループへ SIGKILL を送り、消えたことを確かめられたら true を返す。
func stopProcessGroup(pgid int) bool {
	gone := func() bool { return errors.Is(syscall.Kill(-pgid, 0), syscall.ESRCH) }
	if !gone() {
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
	}
	for i := 0; i < 40 && !gone(); i++ {
		time.Sleep(50 * time.Millisecond)
	}
	return gone()
}

func blobID(content []byte, format string) string {
	var h hash.Hash = sha1.New()
	if format == "sha256" {
		h = sha256.New()
	}
	fmt.Fprintf(h, "blob %d\x00", len(content))
	h.Write(content)
	return hex.EncodeToString(h.Sum(nil))
}

type treeEntry struct{ mode, oid string }

func lsTree(run func([]string) ([]byte, error), rev string) (map[string]treeEntry, error) {
	out, err := run([]string{"ls-tree", "-r", "-z", "--full-tree", rev})
	if err != nil {
		return nil, err
	}
	m := map[string]treeEntry{}
	for _, line := range strings.Split(string(out), "\x00") {
		if line == "" {
			continue
		}
		tab := strings.IndexByte(line, '\t')
		if tab < 0 {
			continue
		}
		f := strings.Fields(line[:tab])
		if len(f) < 3 {
			continue
		}
		m[line[tab+1:]] = treeEntry{mode: f[0], oid: f[2]}
	}
	return m, nil
}

// ImportOptions は ImportCommit の入力。
type ImportOptions struct {
	Worktree string
	// Candidate は検証候補（ワーカーが書き込めないディレクトリへ複製した worktree）。
	Candidate string
	// ExpectSnapshot は検証候補の署名。worktree がこれと同一かを確かめる。
	ExpectSnapshot map[string]string
	Scratch        string
	Commit         string
	Parent         string
}

// ImportCommit は、サンドボックス内で作ったコミットを検証してから元のリポジトリへ取り込む。次をすべて確かめる。
//   - コミットの親が、作る前の HEAD であること
//   - コミットのツリーの内容と実行ビットが、検証候補と一致すること
//   - worktree の現在の内容が、検証候補の署名と同一であること
//
// 検証は作業用リポジトリ側で行い、通らなかった候補のオブジェクトは元のリポジトリに入れない。
// Git に内容の変換（フィルター・正規化）をさせないため、比較は Git を使わずに行う。
func ImportCommit(o ImportOptions) (string, []string) {
	commit := strings.TrimSpace(o.Commit)
	parent := strings.TrimSpace(o.Parent)
	if !oidRE.MatchString(commit) {
		return "", []string{"コミット ID の形式が不正です: " + commit}
	}
	if !oidRE.MatchString(parent) {
		return "", []string{"親コミット ID の形式が不正です: " + parent}
	}
	wt := func(args []string) ([]byte, error) { return Git(o.Worktree, args, nil) }
	sc := func(args []string) ([]byte, error) {
		return Git(o.Scratch, append([]string{"--git-dir", o.Scratch}, args...), nil)
	}
	var errs []string
	headOut, err := wt([]string{"rev-parse", "HEAD"})
	if err != nil {
		return "", []string{err.Error()}
	}
	head := strings.TrimSpace(string(headOut))
	// 同じ候補での再実行（前回 ref の更新後に中断した場合）は、インデックスの更新だけをやり直す
	resumed := head == commit
	if !resumed && head != parent {
		return "", []string{fmt.Sprintf("HEAD (%s) がコミット作成前の HEAD (%s) から動いています", head, parent)}
	}
	// worktree が検証候補のままか（検証の後に書き換えられていないか）
	now := SnapshotFiles(o.Worktree)
	var drift []string
	seenKeys := map[string]bool{}
	for k := range o.ExpectSnapshot {
		seenKeys[k] = true
	}
	for k := range now {
		seenKeys[k] = true
	}
	for k := range seenKeys {
		a, oka := o.ExpectSnapshot[k]
		b, okb := now[k]
		if oka != okb || a != b {
			drift = append(drift, k)
		}
	}
	if len(drift) > 0 {
		if len(drift) > 20 {
			drift = drift[:20]
		}
		errs = append(errs, "検証候補を作った後に worktree が変わっています: "+strings.Join(drift, ", "))
	}
	source := sc
	if resumed {
		source = wt
	}
	body, err := source([]string{"cat-file", "commit", commit})
	if err != nil {
		return "", append(errs, "候補のコミットを読めません: "+err.Error())
	}
	tree, err := lsTree(source, commit)
	if err != nil {
		return "", append(errs, "候補のコミットを読めません: "+err.Error())
	}
	header := string(body)
	if i := strings.Index(header, "\n\n"); i >= 0 {
		header = header[:i]
	}
	var parents []string
	for _, m := range parentRE.FindAllStringSubmatch(header, -1) {
		parents = append(parents, m[1])
	}
	if len(parents) != 1 || parents[0] != parent {
		errs = append(errs, fmt.Sprintf("コミットの親が %s ではありません（%s）", parent, strings.Join(parents, ", ")))
	}
	fmtOut, err := wt([]string{"rev-parse", "--show-object-format"})
	format := "sha1"
	if err == nil && strings.TrimSpace(string(fmtOut)) == "sha256" {
		format = "sha256"
	}
	parentTree, err := lsTree(wt, parent)
	if err != nil {
		return "", append(errs, err.Error())
	}
	var submodules []string
	for p, e := range tree {
		if e.mode == "160000" {
			submodules = append(submodules, p)
		}
	}
	// 検証候補のうち Git の無視設定に一致する未追跡ファイル（.gitignore を読むだけで、コマンドは動かない）
	ignOut, err := wt([]string{"--work-tree", o.Candidate, "ls-files", "-z", "--others", "--ignored", "--exclude-standard"})
	if err != nil {
		return "", append(errs, err.Error())
	}
	ignored := map[string]bool{}
	for _, s := range strings.Split(string(ignOut), "\x00") {
		if s != "" {
			ignored[s] = true
		}
	}
	seen := map[string]bool{}
	WalkWorktree(o.Candidate, func(rel, abs string, kind EntryKind) {
		for _, s := range submodules {
			if rel == s || strings.HasPrefix(rel, s+"/") {
				return
			}
		}
		if kind == KindReplaced || kind == KindError {
			errs = append(errs, fmt.Sprintf("検証候補の %s を安全に読めません（%s）", rel, kind))
			return
		}
		if ignored[rel] {
			return
		}
		seen[rel] = true
		e, ok := tree[rel]
		if !ok {
			errs = append(errs, fmt.Sprintf("検証候補の %s がコミットに含まれていません", rel))
			return
		}
		if kind == KindSymlink {
			target, err := os.Readlink(abs)
			if e.mode != "120000" || err != nil || blobID([]byte(target), format) != e.oid {
				errs = append(errs, rel+" のシンボリックリンクがコミットと検証候補で異なります")
			}
			return
		}
		d := ReadDigest(abs, DigestOptions{Format: format})
		if d.Blob == "" {
			errs = append(errs, fmt.Sprintf("検証候補の %s を通常ファイルとして読めません（%s）", rel, d.Sig))
			return
		}
		// 取り込むコミットの内容が、検証したバイト列そのものであることを確かめる。
		// Git による変換（改行コードの正規化・フィルタードライバー・ident・working-tree-encoding）を受けたファイルは不一致になる
		if d.Blob != e.oid {
			errs = append(errs, rel+" の内容がコミットと検証候補で異なります（改行コードの正規化や Git LFS などのフィルターで変換されるファイルには対応していません）")
		}
		want := "100644"
		if d.Executable {
			want = "100755"
		}
		if e.mode != want {
			errs = append(errs, fmt.Sprintf("%s のモード（%s）が検証候補（%s）と異なります", rel, e.mode, want))
		}
	})
	for p, e := range tree {
		if e.mode == "160000" {
			if parentTree[p].oid != e.oid {
				errs = append(errs, "サブモジュール "+p+" の参照が変わっています")
			}
		} else if !seen[p] {
			errs = append(errs, "コミットの "+p+" が検証候補にありません")
		}
	}
	if len(errs) > 0 {
		return "", errs
	}
	// インデックスを一時ファイルに作ってから ref を進め、最後に置き換える（途中で失敗しても HEAD だけが進んだ状態にしない）
	idxOut, err := wt([]string{"rev-parse", "--path-format=absolute", "--git-path", "index"})
	if err != nil {
		return "", []string{err.Error()}
	}
	index := strings.TrimSpace(string(idxOut))
	if _, err := os.Lstat(index + ".lock"); err == nil {
		return "", []string{"インデックスが使用中です（" + index + ".lock）"}
	}
	if !resumed {
		if _, err := wt([]string{"fetch", "-q", "--no-tags", "--no-write-fetch-head", "--no-auto-maintenance", o.Scratch, commit}); err != nil {
			return "", []string{err.Error()}
		}
	}
	tmpIndex := filepath.Join(filepath.Dir(index), "index.yesand-import")
	if _, err := Git(o.Worktree, []string{"read-tree", commit}, map[string]string{"GIT_INDEX_FILE": tmpIndex}); err != nil {
		return "", []string{err.Error()}
	}
	if !resumed {
		if _, err := wt([]string{"update-ref", "-m", "yesand internal import-commit", "HEAD", commit, parent}); err != nil {
			return "", []string{err.Error()}
		}
	}
	if err := os.Rename(tmpIndex, index); err != nil {
		return "", []string{err.Error()}
	}
	return commit, nil
}
