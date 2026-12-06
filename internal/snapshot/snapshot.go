// Package snapshot は、実行開始時に依存する定義一式を .state/runs/<run_id>/definition-snapshot/ へ凍結する。
// 当該実行（--resume による再開を含む）は常にスナップショットだけを参照する。
package snapshot

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"github.com/et8x8/melon/internal/config"
	"github.com/et8x8/melon/internal/defs"
	"github.com/et8x8/melon/internal/value"
)

// DirName はスナップショットのディレクトリ名。
const DirName = "definition-snapshot"

// Dir は実行の状態ディレクトリの中のスナップショットの置き場。
func Dir(runDir string) string { return filepath.Join(runDir, DirName) }

// Dependencies はワークフローが依存する定義ファイル（定義ディレクトリからの相対パス → 内容）を返す。
// workflow・参照する全 steps・sessions の workers・workers が参照する agents・それらの prompts・config.yaml。
// 依存の探索に使った内容をそのまま返す（探索と複製の間に元のファイルが変わっても、別の版を混ぜない）。
func Dependencies(root *os.Root, workflowID string) (map[string][]byte, error) {
	repo := &loader{root: root, contents: map[string][]byte{}}
	files := map[string]bool{config.FileName: true}
	if err := repo.read(config.FileName); err != nil {
		return nil, err
	}
	wf, err := repo.load(defs.KindWorkflow, workflowID)
	if err != nil {
		return nil, err
	}
	files[wf.RelPath] = true
	workers := map[string]bool{}
	if sm, ok := wf.Body["sessions"].(map[string]any); ok {
		for _, spec := range sm {
			if m, ok := spec.(map[string]any); ok {
				if w, ok := m["worker"].(string); ok {
					workers[w] = true
				}
			}
		}
	}
	// steps/ は呼び出しをたどって集める（循環は起動前検証で拒否済みだが、念のため訪問済みを記録する）
	seen := map[string]bool{}
	var visit func(body map[string]any) error
	visit = func(body map[string]any) error {
		var walk func(list any) error
		walk = func(list any) error {
			arr, _ := list.([]any)
			for _, e := range arr {
				s, ok := e.(map[string]any)
				if !ok {
					continue
				}
				if s["type"] == "step" {
					uses, _ := s["uses"].(string)
					id, err := defs.StepIDFromUses(uses)
					if err != nil {
						return err
					}
					if !seen[id] {
						seen[id] = true
						d, err := repo.load(defs.KindStep, id)
						if err != nil {
							return err
						}
						files[d.RelPath] = true
						if err := visit(d.Body); err != nil {
							return err
						}
					}
				}
				if s["type"] == "group" {
					if err := walk(s["steps"]); err != nil {
						return err
					}
				}
			}
			return nil
		}
		return walk(body["steps"])
	}
	if err := visit(wf.Body); err != nil {
		return nil, err
	}
	addPrompts := func(list any) error {
		arr, _ := list.([]any)
		for _, p := range arr {
			var rel string
			switch pv := p.(type) {
			case string:
				rel = pv
			case map[string]any:
				rel, _ = pv["file"].(string)
			}
			if rel == "" {
				continue
			}
			c, err := defs.CleanRel(rel)
			if err != nil {
				return err
			}
			if err := repo.read(c); err != nil {
				return err
			}
			files[c] = true
		}
		return nil
	}
	for w := range workers {
		d, err := repo.load(defs.KindWorker, w)
		if err != nil {
			return nil, err
		}
		files[d.RelPath] = true
		if err := addPrompts(d.Body["prompts"]); err != nil {
			return nil, err
		}
		if ref, ok := d.Body["agent"].(string); ok {
			id, err := defs.AgentIDFromRef(ref)
			if err != nil {
				return nil, err
			}
			a, err := repo.load(defs.KindAgent, id)
			if err != nil {
				return nil, err
			}
			files[a.RelPath] = true
			for _, c := range value.AsArray(a.Body["candidates"]) {
				if m, ok := c.(map[string]any); ok {
					if err := addPrompts(m["prompts"]); err != nil {
						return nil, err
					}
				}
			}
		}
	}
	out := map[string][]byte{}
	for f := range files {
		out[f] = repo.contents[f]
	}
	return out, nil
}

type loader struct {
	root     *os.Root
	contents map[string][]byte
}

func (l *loader) read(rel string) error {
	if _, ok := l.contents[rel]; ok {
		return nil
	}
	data, err := defs.ReadFile(l.root, rel, defs.MaxDefinitionBytes)
	if err != nil {
		return fmt.Errorf("定義スナップショットに %s を複製できません: %w", rel, err)
	}
	l.contents[rel] = data
	return nil
}

func (l *loader) load(kind defs.Kind, id string) (*defs.Definition, error) {
	if !defs.ValidID(id) {
		return nil, fmt.Errorf("%s 定義の ID %q が不正です", kind, id)
	}
	for _, ext := range []string{".yaml", ".yml"} {
		rel := kind.Dir() + "/" + id + ext
		if _, err := l.root.Lstat(rel); err != nil {
			continue
		}
		if err := l.read(rel); err != nil {
			return nil, err
		}
		return defs.ParseDefinition(l.contents[rel], rel)
	}
	return nil, fmt.Errorf("%s 定義 %q が見つかりません", kind, id)
}

// Freeze は依存する定義一式を dest へ複製する（シンボリックリンクはたどらず、通常のファイルだけを複製する）。
// dest は存在しないこと。複製したファイルは読み取り専用にする。
func Freeze(root *os.Root, workflowID, dest string) ([]string, error) {
	files, err := Dependencies(root, workflowID)
	if err != nil {
		return nil, err
	}
	if _, err := os.Lstat(dest); err == nil {
		return nil, fmt.Errorf("%s が既にあります", dest)
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err := os.MkdirAll(dest, 0o700); err != nil {
		return nil, err
	}
	names := make([]string, 0, len(files))
	for rel := range files {
		names = append(names, rel)
	}
	sort.Strings(names)
	for _, rel := range names {
		data := files[rel]
		p := filepath.Join(dest, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			return nil, err
		}
		if err := os.WriteFile(p, data, 0o400); err != nil {
			return nil, err
		}
	}
	return names, nil
}
