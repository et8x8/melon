// Package lifecycle は、ワークフロー完了後の継続実行（--continue-from）と片付け（yesand close）を扱う。
// 実行は continuedFrom で前の実行につながる「チェーン」になる。worktree と名前付きセッションはチェーンの先端が引き継ぐ。
package lifecycle

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/et8x8/melon/internal/state"
)

// ChainOf は runID を含むチェーンの全実行（古い順）。
func ChainOf(root, runID string) ([]*state.RunState, error) {
	all := state.List(root)
	byID := map[string]*state.RunState{}
	for _, r := range all {
		byID[r.RunID] = r
	}
	head, ok := byID[runID]
	if !ok {
		return nil, fmt.Errorf("実行 %s の状態が見つかりません", runID)
	}
	seen := map[string]bool{head.RunID: true}
	for head.ContinuedFrom != "" {
		prev, ok := byID[head.ContinuedFrom]
		if !ok || seen[prev.RunID] {
			break
		}
		head = prev
		seen[head.RunID] = true
	}
	// 先頭から、引き継いだ実行をたどる。分岐している場合は、どちらが worktree を使っているか決められないので中止する
	chain := []*state.RunState{head}
	in := map[string]bool{head.RunID: true}
	for {
		last := chain[len(chain)-1]
		var next []*state.RunState
		for _, r := range all {
			if r.ContinuedFrom == last.RunID && !in[r.RunID] {
				next = append(next, r)
			}
		}
		if len(next) > 1 {
			var ids []string
			for _, r := range next {
				ids = append(ids, r.RunID)
			}
			return nil, fmt.Errorf("実行 %s を複数の実行（%s）が引き継いでいます。状態を確認してください", last.RunID, strings.Join(ids, ", "))
		}
		if len(next) == 0 {
			break
		}
		chain = append(chain, next[0])
		in[next[0].RunID] = true
	}
	return chain, nil
}

// Inherit は --continue-from で始める実行の状態に引き継ぐ値を、新しい実行の状態 st へ設定する。
// 引き継げるのは、終了済み（成功・失敗）で片付けていないチェーンの先端だけ。
func Inherit(root, runID string, st *state.RunState) (*state.RunState, error) {
	chain, err := ChainOf(root, runID)
	if err != nil {
		return nil, err
	}
	tip := chain[len(chain)-1]
	for _, r := range chain {
		if r.Closed {
			return nil, fmt.Errorf("実行 %s は yesand close で片付け済みです", tip.RunID)
		}
		if r.StopUnconfirmed || len(r.LaunchingTerminals) > 0 {
			return nil, fmt.Errorf("実行 %s のチェーンに停止を確認できなかったワーカーがあるため、引き継げません", tip.RunID)
		}
	}
	if tip.Status != "succeeded" && tip.Status != "failed" {
		return nil, fmt.Errorf("実行 %s はまだ終了していません（%s）。終了後に引き継いでください", tip.RunID, tip.Status)
	}
	sessions := map[string]*state.SessionRecord{}
	for name, rec := range tip.Sessions {
		b, _ := json.Marshal(rec)
		var cp state.SessionRecord
		_ = json.Unmarshal(b, &cp)
		if cp.Live != nil {
			// ターミナルは閉じている。承認済みの追加権限は、その実行の中だけで有効とする
			cp.Live.Closed = true
			cp.Live.ExtraPermission = nil
		}
		sessions[name] = &cp
	}
	st.Worktree = tip.Worktree
	st.ContinuedFrom = tip.RunID
	st.Sessions = sessions
	st.Project = tip.Project
	if tip.ProjectRepo != nil {
		r := *tip.ProjectRepo
		st.ProjectRepo = &r
	}
	st.BaseCommit = tip.BaseCommit
	// 前の実行の最後に確認した .git の状態から、実行の間に変わっていないかを最初に確かめる
	st.GitIdentity = tip.GitIdentity
	st.WorktreeCreated = tip.WorktreeCreated
	if tip.WorktreeIdentity != nil {
		id := *tip.WorktreeIdentity
		st.WorktreeIdentity = &id
	}
	return tip, nil
}

// SessionStateDirs はチェーンの実行が持つ、セッションの状態のディレクトリ（.state/runs/<実行 ID>/sessions）。
// 記録されたパスではなく実行 ID から組み立て、実体が .state/runs/ の中にあるものだけを返す。
func SessionStateDirs(root string, chain []*state.RunState) []string {
	base, err := filepath.EvalSymlinks(state.RunsDir(root))
	if err != nil {
		return nil
	}
	var out []string
	for _, r := range chain {
		if !state.ValidRunID(r.RunID) {
			continue
		}
		d := filepath.Join(base, r.RunID, "sessions")
		st, err := os.Lstat(d)
		if err != nil || !st.IsDir() {
			continue
		}
		real, err := filepath.EvalSymlinks(d)
		if err != nil || real != d {
			continue
		}
		out = append(out, real)
	}
	return out
}

// Lock はチェーン単位のロック（.state/locks/<チェーンの先頭の実行 ID>.lock）。継続実行の開始・再開と片付けを排他にする。
type Lock struct {
	file     string
	released bool
}

// LockChain はチェーンのロックを取る。異常終了で残った場合は、メッセージに従って手で消す。
func LockChain(root, runID string) (*Lock, error) {
	head := runID
	if chain, err := ChainOf(root, runID); err == nil {
		head = chain[0].RunID
	}
	if !state.ValidRunID(head) {
		return nil, fmt.Errorf("不正な実行 ID です: %s", head)
	}
	dir := filepath.Join(state.StateDir(root), "locks")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	file := filepath.Join(dir, head+".lock")
	fd, err := syscall.Open(file, syscall.O_WRONLY|syscall.O_CREAT|syscall.O_EXCL|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		if errors.Is(err, syscall.EEXIST) {
			return nil, fmt.Errorf("実行 %s のチェーンを別の処理（継続実行の開始・再開・片付け）が使っています。異常終了で残っている場合は %s を削除してください", head, file)
		}
		return nil, err
	}
	f := os.NewFile(uintptr(fd), file)
	_, _ = f.WriteString(strconv.Itoa(os.Getpid()))
	_ = f.Close()
	return &Lock{file: file}, nil
}

// Release はロックを外す（何度呼んでもよい）。
func (l *Lock) Release() {
	if l == nil || l.released {
		return
	}
	l.released = true
	_ = os.Remove(l.file)
}

// PIDAlive はプロセスが生きているか。
func PIDAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}
