// Package clisessions は、CLI の会話（セッション）の記録を読み取る。
//   - 会話の ID を求める（Claude Code は起動時に指定、Codex は記録のファイル名から読み取る）
//   - 会話の記録の最後の応答から、コンテキストの使用率の近似値を求める
//
// 記録は CLI の隔離設定ディレクトリ（ワーカーが書き込める）にあり、形式は CLI の内部仕様（公開仕様ではない）。
// そのため、上限付き・リンクをたどらない方法で読み、読めない・形式が違う場合は求められないものとして扱う。
package clisessions

import (
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"

	"github.com/et8x8/melon/internal/config"
	"github.com/et8x8/melon/internal/glob"
)

const logTailBytes = 4 * 1024 * 1024
const maxEntries = 20000

var uuidRE = regexp.MustCompile(`(?i)[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

var errBudget = errors.New("budget")
var errScan = errors.New("scan")

type budget struct{ left int }

// IsolatedConfigDir は起動用ディレクトリの中の、CLI の隔離設定ディレクトリ（会話の記録の置き場）。
func IsolatedConfigDir(launchDir, cli string, a *config.CLIAdapter) string {
	if a == nil || a.IsolatedConfig == nil || len(a.IsolatedConfig.Env) == 0 {
		return ""
	}
	return filepath.Join(launchDir, "cli-config", cli, a.IsolatedConfig.Env[0])
}

// listDir は root の中の dir の直下の項目を、予算の範囲で読む。root を os.Root として開き、その中だけをたどる
// （途中のディレクトリをシンボリックリンクへ差し替えられても root の外は読まない。dir 自体がリンクなら読まない）。
// 存在しなければ空。存在するのに確かめられない・読めないときは errScan（一覧が不完全なまま使わないため）。
func listDir(root, dir string, b *budget) ([]os.DirEntry, error) {
	rel, err := filepath.Rel(root, dir)
	if err != nil || rel == ".." || strings.HasPrefix(rel, "../") {
		return nil, errScan
	}
	r, err := os.OpenRoot(root)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, errScan
	}
	defer r.Close()
	st, err := r.Lstat(rel)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, errScan
	}
	if !st.IsDir() {
		return nil, errScan
	}
	// FIFO などへ差し替えられても止まらないよう、ブロックせずに開く
	f, err := r.OpenFile(rel, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_DIRECTORY, 0)
	if err != nil {
		return nil, errScan
	}
	defer f.Close()
	// 開いた記述子で、確かめたディレクトリと同じものであることを確かめる（確認と開く間の差し替えを拒否する）
	if fst, err := f.Stat(); err != nil || !fst.IsDir() || !os.SameFile(fst, st) {
		return nil, errScan
	}
	var out []os.DirEntry
	for {
		es, err := f.ReadDir(256)
		for _, e := range es {
			b.left--
			if b.left < 0 {
				return nil, errBudget
			}
			out = append(out, e)
		}
		if err != nil {
			break
		}
	}
	return out, nil
}

type logFile struct{ dir, name, id string }

// Claude Code: <設定ディレクトリ>/projects/<作業ディレクトリ>/<会話 ID>.jsonl
func claudeLog(root, sessionID string, b *budget) (*logFile, error) {
	if !uuidRE.MatchString(sessionID) {
		return nil, nil
	}
	projects := filepath.Join(root, "projects")
	es, err := listDir(root, projects, b)
	if err != nil {
		return nil, err
	}
	for _, e := range es {
		if !e.IsDir() {
			continue
		}
		d := filepath.Join(projects, e.Name())
		fs, err := listDir(root, d, b)
		if err != nil {
			return nil, err
		}
		for _, f := range fs {
			if f.Type().IsRegular() && f.Name() == sessionID+".jsonl" {
				return &logFile{dir: d, name: f.Name(), id: sessionID}, nil
			}
		}
	}
	return nil, nil
}

var rolloutRE = regexp.MustCompile(`^rollout-.*\.jsonl$`)

// Codex: <CODEX_HOME>/sessions/<年>/<月>/<日>/rollout-<時刻>-<会話 ID>.jsonl の一覧
func codexRollouts(root string, b *budget) ([]logFile, error) {
	var out []logFile
	var walk func(d string, depth int) error
	walk = func(d string, depth int) error {
		es, err := listDir(root, d, b)
		if err != nil {
			return err
		}
		for _, e := range es {
			p := filepath.Join(d, e.Name())
			if e.IsDir() && depth < 4 {
				if err := walk(p, depth+1); err != nil {
					return err
				}
			} else if e.Type().IsRegular() && rolloutRE.MatchString(e.Name()) {
				n := e.Name()
				tail := n
				if len(n) > len(".jsonl")+40 {
					tail = n[len(n)-len(".jsonl")-40:]
				}
				if m := uuidRE.FindString(tail); m != "" {
					out = append(out, logFile{dir: d, name: n, id: strings.ToLower(m)})
				}
			}
		}
		return nil
	}
	if err := walk(filepath.Join(root, "sessions"), 1); err != nil {
		return nil, err
	}
	return out, nil
}

// ListSessionIDs は隔離設定ディレクトリにある会話の ID の一覧（起動時に ID を指定できない CLI 用）。求められなければ ok が偽。
func ListSessionIDs(format, dir string) ([]string, bool) {
	if dir == "" || format != "codex-rollout" {
		return nil, false
	}
	logs, err := codexRollouts(dir, &budget{left: maxEntries})
	if err != nil {
		return nil, false
	}
	seen := map[string]bool{}
	out := []string{}
	for _, l := range logs {
		if !seen[l.id] {
			seen[l.id] = true
			out = append(out, l.id)
		}
	}
	return out, true
}

// SessionExists は会話の記録が隔離設定ディレクトリにあるか（再開する前の照合）。
func SessionExists(format, dir, sessionID string) bool {
	if dir == "" {
		return false
	}
	switch format {
	case "claude-jsonl":
		l, err := claudeLog(dir, sessionID, &budget{left: maxEntries})
		return err == nil && l != nil
	case "codex-rollout":
		logs, err := codexRollouts(dir, &budget{left: maxEntries})
		if err != nil {
			return false
		}
		id := strings.ToLower(sessionID)
		for _, l := range logs {
			if l.id == id {
				return true
			}
		}
	}
	return false
}

func num(v any) float64 {
	f, ok := v.(float64)
	if !ok || math.IsNaN(f) || math.IsInf(f, 0) || f < 0 {
		return 0
	}
	return f
}

func contextWindow(a *config.CLIAdapter, model string) float64 {
	if model == "" {
		return 0
	}
	keys := make([]string, 0, len(a.ContextWindows))
	for k := range a.ContextWindows {
		keys = append(keys, k)
	}
	// 長い（具体的な）パターンを先に照合する
	sortByLenDesc(keys)
	for _, g := range keys {
		if glob.Match(g, model) && a.ContextWindows[g] > 0 {
			return a.ContextWindows[g]
		}
	}
	return 0
}

func sortByLenDesc(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && (len(s[j]) > len(s[j-1]) || (len(s[j]) == len(s[j-1]) && s[j] < s[j-1])); j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

// ContextUsagePercent は会話の最後の応答時点の、コンテキストの使用率（%）の近似値。求められなければ ok が偽。
//   - Claude Code: 最後の応答の usage（入力 + キャッシュ読み取り + キャッシュ作成 + 出力）÷ モデルのコンテキスト長（設定の対応表）
//   - Codex: 最後の token_count の last_token_usage.total_tokens ÷ model_context_window
func ContextUsagePercent(a *config.CLIAdapter, dir, sessionID string) (float64, bool) {
	format := a.SessionLog
	if dir == "" || sessionID == "" || format == "" {
		return 0, false
	}
	var log *logFile
	b := &budget{left: maxEntries}
	if format == "claude-jsonl" {
		l, err := claudeLog(dir, sessionID, b)
		if err != nil {
			return 0, false
		}
		log = l
	} else {
		logs, err := codexRollouts(dir, b)
		if err != nil {
			return 0, false
		}
		id := strings.ToLower(sessionID)
		for i := range logs {
			if logs[i].id == id {
				log = &logs[i]
				break
			}
		}
	}
	if log == nil {
		return 0, false
	}
	// 記録は隔離設定ディレクトリを os.Root として開き、その中だけを読む（途中のディレクトリをリンクへ差し替えられても外を読まない）
	text, ok := readTailInRoot(dir, log.dir, log.name)
	if !ok {
		return 0, false
	}
	lines := strings.Split(text, "\n")
	var used, window float64
	found := false
	for i := len(lines) - 1; i >= 0 && !found; i-- {
		l := strings.TrimSpace(lines[i])
		if l == "" {
			continue
		}
		var v map[string]any
		if json.Unmarshal([]byte(l), &v) != nil {
			continue
		}
		if format == "claude-jsonl" {
			msg, _ := v["message"].(map[string]any)
			u, _ := msg["usage"].(map[string]any)
			if u == nil {
				continue
			}
			used = num(u["input_tokens"]) + num(u["cache_read_input_tokens"]) + num(u["cache_creation_input_tokens"]) + num(u["output_tokens"])
			model, _ := msg["model"].(string)
			window = contextWindow(a, model)
			found = true
			continue
		}
		p, _ := v["payload"].(map[string]any)
		info, _ := p["info"].(map[string]any)
		if v["type"] != "event_msg" || p["type"] != "token_count" || info == nil {
			continue
		}
		ltu, _ := info["last_token_usage"].(map[string]any)
		used = num(ltu["total_tokens"])
		window = num(info["model_context_window"])
		found = true
	}
	if !found || window <= 0 {
		return 0, false
	}
	return math.Min(100, math.Round(used/window*1000)/10), true
}

// readTailInRoot は root の中の dir/name の末尾を読む（root の外へは出ない。FIFO などで止まらない）。
func readTailInRoot(root, dir, name string) (string, bool) {
	rel, err := filepath.Rel(root, filepath.Join(dir, name))
	if err != nil || strings.HasPrefix(rel, "..") {
		return "", false
	}
	r, err := os.OpenRoot(root)
	if err != nil {
		return "", false
	}
	defer r.Close()
	f, err := r.OpenFile(rel, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return "", false
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return "", false
	}
	n := st.Size()
	if n > logTailBytes {
		n = logTailBytes
	}
	buf := make([]byte, n)
	read, err := f.ReadAt(buf, st.Size()-n)
	if err != nil && read != int(n) {
		return "", false
	}
	return string(buf[:read]), true
}
