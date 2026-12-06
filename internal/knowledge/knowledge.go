// Package knowledge は自己改善ループの生の学び（knowledge/raw/）の記録と件数確認を行う。
package knowledge

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/et8x8/melon/internal/saferead"
	"github.com/et8x8/melon/internal/state"
)

// Meta は生の学びのメタデータ。
type Meta struct {
	Source  string `yaml:"source"` // worker | escalation | commander | shim
	Worker  string `yaml:"worker,omitempty"`
	Run     string `yaml:"run,omitempty"`
	Step    string `yaml:"step,omitempty"`
	Project string `yaml:"project,omitempty"`
}

// RawDir は生の学びの置き場。
func RawDir(root string) string { return filepath.Join(root, "knowledge", "raw") }

var slugRE = regexp.MustCompile(`[^A-Za-z0-9_-]+`)

// openRawDir は knowledge/raw/ を開く（なければ作る）。運用定義ディレクトリから 1 段ずつ、開いたディレクトリの記述子を基準に
// たどり、knowledge/ と raw/ がシンボリックリンクなら書き込まない（knowledge/ に書き込めるワーカーが、リンクで書き込み先を差し替えられないようにする）。
func openRawDir(root string) (*os.Root, error) {
	cur, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	for _, name := range []string{"knowledge", "raw"} {
		st, err := cur.Lstat(name)
		if errors.Is(err, os.ErrNotExist) {
			if err := cur.Mkdir(name, 0o755); err != nil && !errors.Is(err, os.ErrExist) {
				cur.Close()
				return nil, err
			}
			st, err = cur.Lstat(name)
		}
		if err != nil {
			cur.Close()
			return nil, err
		}
		if !st.IsDir() {
			cur.Close()
			return nil, fmt.Errorf("%s が実ディレクトリではありません（シンボリックリンクなど）", filepath.Join(root, "knowledge"))
		}
		next, err := cur.OpenRoot(name)
		cur.Close()
		if err != nil {
			return nil, err
		}
		// 確かめたディレクトリと、開いたディレクトリが同じものであること（確認と開く間の差し替えを拒否する）
		if got, err := next.Stat("."); err != nil || !os.SameFile(got, st) {
			next.Close()
			return nil, fmt.Errorf("%s が確認の後に差し替えられました", filepath.Join(root, "knowledge"))
		}
		cur = next
	}
	return cur, nil
}

// Record は生の学びを 1 件 1 ファイルで追加する（並列ワーカーの書き込み衝突を避けるため）。
func Record(root string, meta Meta, body string) (string, error) {
	r, err := openRawDir(root)
	if err != nil {
		return "", err
	}
	defer r.Close()
	slug := meta.Worker
	if slug == "" {
		slug = meta.Source
	}
	slug = slugRE.ReplaceAllString(slug, "-")
	name := time.Now().UTC().Format("20060102-150405") + "-" + slug + "-" + state.RandomHex(2) + ".md"
	front := struct {
		RecordedAt string `yaml:"recorded_at"`
		Meta       `yaml:",inline"`
	}{RecordedAt: state.Now(), Meta: meta}
	fm, err := yaml.Marshal(front)
	if err != nil {
		return "", err
	}
	content := "---\n" + string(fm) + "---\n\n" + strings.TrimSpace(body) + "\n"
	f, err := r.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return "", err
	}
	if _, err := f.WriteString(content); err != nil {
		f.Close()
		return "", err
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	return filepath.Join(RawDir(root), name), nil
}

// ListRaw は未整理の生の学び（archive/ を除く .md）の一覧。
func ListRaw(root string) []string {
	entries, err := os.ReadDir(RawDir(root))
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if e.Type().IsRegular() && strings.HasSuffix(e.Name(), ".md") {
			out = append(out, filepath.Join(RawDir(root), e.Name()))
		}
	}
	sort.Strings(out)
	return out
}

const maxLearningBytes = 256 * 1024

// CollectWorkerLearnings はワーカーの出力ディレクトリにある learnings.md を knowledge/raw/ へ移し、記録したファイルを返す。
func CollectWorkerLearnings(root, outputDir string, meta Meta, expectedRealDir, name string) (string, error) {
	file := filepath.Join(outputDir, name)
	// ワーカーが書き込める場所なので、シンボリックリンクや特殊ファイル経由で任意のファイルを読まないようにする
	text, err := saferead.ReadFile(outputDir, name, maxLearningBytes, expectedRealDir)
	if err != nil {
		r := saferead.ReasonOf(err)
		if r == saferead.Missing {
			if st, lerr := os.Lstat(file); lerr != nil || st.Mode()&os.ModeSymlink == 0 {
				return "", nil
			}
		}
		if r != saferead.DirMoved {
			saferead.RemoveEntry(file)
		}
		return Record(root, meta, "（"+name+" を取り込みませんでした: "+saferead.Describe(name, err)+"）")
	}
	saferead.RemoveEntry(file)
	if strings.TrimSpace(text) == "" {
		return "", nil
	}
	return Record(root, meta, text)
}
