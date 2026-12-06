// Package defs は、運用定義ディレクトリの定義ファイル（先頭 YAML ヘッダ + 本体のマルチドキュメント YAML）を読み込む。
package defs

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"regexp"
	"sort"
	"strings"
	"sync"

	"go.yaml.in/yaml/v3"

	"github.com/et8x8/melon/internal/value"
)

// Kind は定義の種別。
type Kind string

// 定義の種別。
const (
	KindWorkflow Kind = "workflow"
	KindStep     Kind = "step"
	KindWorker   Kind = "worker"
	KindAgent    Kind = "agent"
)

// Kinds は定義の種別の一覧（カタログの表示順）。
var Kinds = []Kind{KindWorkflow, KindStep, KindWorker, KindAgent}

// Dir は種別ごとの配置ディレクトリ名を返す。
func (k Kind) Dir() string {
	switch k {
	case KindWorkflow:
		return "workflows"
	case KindStep:
		return "steps"
	case KindWorker:
		return "workers"
	case KindAgent:
		return "agents"
	}
	return string(k)
}

// MaxDefinitionBytes は定義ファイル 1 つの上限。
const MaxDefinitionBytes = 4 * 1024 * 1024

// Error は定義ファイルの読み込みエラー。
type Error struct {
	File string
	Msg  string
}

func (e *Error) Error() string { return e.File + ": " + e.Msg }

// Definition は読み込んだ定義ファイル。
type Definition struct {
	Header map[string]any
	Body   map[string]any
	// RelPath は定義ディレクトリからの相対パス（/ 区切り）。
	RelPath string
	// Text はファイルの内容。
	Text string
}

// ID はヘッダの id（文字列でなければ空）。
func (d *Definition) ID() string {
	s, _ := d.Header["id"].(string)
	return s
}

// Stem はファイル名から拡張子を除いたもの。
func (d *Definition) Stem() string {
	b := path.Base(d.RelPath)
	return strings.TrimSuffix(strings.TrimSuffix(b, ".yaml"), ".yml")
}

// ReadFile は root（os.Root）の中の相対パスの通常ファイルを、シンボリックリンクをたどらずに上限付きで読む。
func ReadFile(root *os.Root, rel string, maxBytes int64) ([]byte, error) {
	st, err := root.Lstat(rel)
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("%s は通常のファイルではありません（シンボリックリンクなど）", rel)
	}
	f, err := root.Open(rel)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fst, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fst.Mode().IsRegular() || !os.SameFile(st, fst) {
		return nil, fmt.Errorf("%s は通常のファイルではありません", rel)
	}
	if fst.Size() > maxBytes {
		return nil, fmt.Errorf("%s が大きすぎます", rel)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("%s が大きすぎます", rel)
	}
	return data, nil
}

// ParseYAMLDocuments はマルチドキュメント YAML を汎用の値として読む（空のドキュメントは除く）。
func ParseYAMLDocuments(data []byte) ([]any, error) {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var out []any
	for {
		var v any
		err := dec.Decode(&v)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		if v != nil {
			out = append(out, value.Normalize(v))
		}
	}
	return out, nil
}

// ParseYAML は単一ドキュメントの YAML を汎用の値として読む（空なら nil）。
func ParseYAML(data []byte) (any, error) {
	docs, err := ParseYAMLDocuments(data)
	if err != nil {
		return nil, err
	}
	if len(docs) == 0 {
		return nil, nil
	}
	if len(docs) > 1 {
		return nil, errors.New("ドキュメントが複数あります")
	}
	return docs[0], nil
}

// ParseDefinition はファイル内容を「ヘッダ」と「本体」に分けて読む。
func ParseDefinition(data []byte, rel string) (*Definition, error) {
	docs, err := ParseYAMLDocuments(data)
	if err != nil {
		return nil, &Error{File: rel, Msg: "YAML 構文エラー: " + err.Error()}
	}
	if len(docs) < 2 {
		return nil, &Error{File: rel, Msg: "先頭 YAML ヘッダ（第1ドキュメント）と本体（第2ドキュメント）の 2 つのドキュメントが必要です"}
	}
	if len(docs) > 2 {
		return nil, &Error{File: rel, Msg: "ドキュメントはヘッダと本体の 2 つまでです"}
	}
	h, ok := docs[0].(map[string]any)
	if !ok {
		return nil, &Error{File: rel, Msg: "ヘッダがマッピングではありません"}
	}
	b, ok := docs[1].(map[string]any)
	if !ok {
		return nil, &Error{File: rel, Msg: "本体がマッピングではありません"}
	}
	return &Definition{Header: h, Body: b, RelPath: rel, Text: string(data)}, nil
}

// ReadHeaderOnly はファイル先頭の YAML ヘッダ（最初の `---` から次の `---` まで）だけを読む（本体は解析しない）。
func ReadHeaderOnly(data []byte, rel string) (map[string]any, error) {
	lines := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
	start := 0
	for start < len(lines) && (strings.TrimSpace(lines[start]) == "" || strings.HasPrefix(lines[start], "#")) {
		start++
	}
	if start >= len(lines) || strings.TrimSpace(lines[start]) != "---" {
		return nil, &Error{File: rel, Msg: "ファイル先頭が `---` で始まっていません（先頭 YAML ヘッダがありません）"}
	}
	end := -1
	for i := start + 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "---" {
			end = i
			break
		}
	}
	if end < 0 {
		return nil, &Error{File: rel, Msg: "ヘッダの終端 `---` がありません"}
	}
	v, err := ParseYAML([]byte(strings.Join(lines[start+1:end], "\n")))
	if err != nil {
		return nil, &Error{File: rel, Msg: "ヘッダの YAML 構文エラー: " + err.Error()}
	}
	h, ok := v.(map[string]any)
	if !ok {
		return nil, &Error{File: rel, Msg: "ヘッダがマッピングではありません"}
	}
	return h, nil
}

var idRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// ValidID は定義 ID としてファイル名に使える文字だけかを返す。
func ValidID(id string) bool { return idRE.MatchString(id) && id != "." && id != ".." }

// ListFiles は種別の定義ファイルの相対パス一覧（拡張子 .yaml / .yml、`_` 始まりは除外）を返す。
func ListFiles(root *os.Root, kind Kind) ([]string, error) {
	f, err := root.Open(kind.Dir())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()
	entries, err := f.ReadDir(-1)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		n := e.Name()
		if !e.Type().IsRegular() || strings.HasPrefix(n, "_") || !(strings.HasSuffix(n, ".yaml") || strings.HasSuffix(n, ".yml")) {
			continue
		}
		out = append(out, kind.Dir()+"/"+n)
	}
	sort.Strings(out)
	return out, nil
}

// StepIDFromUses は `steps/implement-go` や `implement-go` から step ID を取り出す。
func StepIDFromUses(uses string) (string, error) {
	return refID(uses, "steps", "uses", "steps/<id> 形式で指定してください（workflows/ は呼び出せません）")
}

// AgentIDFromRef はワーカーの agent に書く `agents/coder`（または `coder`）からエージェント ID を取り出す。
func AgentIDFromRef(ref string) (string, error) {
	return refID(ref, "agents", "agent", "agents/<id> 形式で指定してください")
}

func refID(ref, dir, label, hint string) (string, error) {
	s := strings.TrimPrefix(ref, "./")
	s = strings.TrimPrefix(s, dir+"/")
	s = strings.TrimSuffix(strings.TrimSuffix(s, ".yaml"), ".yml")
	if strings.Contains(s, "/") || !ValidID(s) {
		return "", fmt.Errorf("%s %q は %s", label, ref, hint)
	}
	return s, nil
}

// Repo は定義ディレクトリ（または定義スナップショット）の定義を読み込んでキャッシュする。
type Repo struct {
	// Dir は定義ディレクトリの絶対パス。
	Dir  string
	root *os.Root

	mu    sync.Mutex
	cache map[string]any
}

// OpenRepo は定義ディレクトリを開く。
func OpenRepo(dir string) (*Repo, error) {
	r, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	return &Repo{Dir: dir, root: r, cache: map[string]any{}}, nil
}

// Root は定義ディレクトリの os.Root を返す。
func (r *Repo) Root() *os.Root { return r.root }

// Close は定義ディレクトリを閉じる。
func (r *Repo) Close() error { return r.root.Close() }

// Load は種別と ID から定義を読み込む。
func (r *Repo) Load(kind Kind, id string) (*Definition, error) {
	if !ValidID(id) {
		return nil, &Error{File: kind.Dir(), Msg: fmt.Sprintf("%s 定義の ID %q が不正です", kind, id)}
	}
	for _, ext := range []string{".yaml", ".yml"} {
		rel := kind.Dir() + "/" + id + ext
		if _, err := r.root.Lstat(rel); err != nil {
			continue
		}
		return r.LoadFile(rel)
	}
	return nil, &Error{File: kind.Dir(), Msg: fmt.Sprintf("%s 定義 %q が見つかりません", kind, id)}
}

// LoadFile は相対パスの定義ファイルを読み込む。
func (r *Repo) LoadFile(rel string) (*Definition, error) {
	data, err := ReadFile(r.root, rel, MaxDefinitionBytes)
	if err != nil {
		return nil, &Error{File: rel, Msg: err.Error()}
	}
	return ParseDefinition(data, rel)
}

func cached[T any](r *Repo, key string, load func() (T, error)) (T, error) {
	r.mu.Lock()
	if v, ok := r.cache[key]; ok {
		r.mu.Unlock()
		return v.(T), nil
	}
	r.mu.Unlock()
	v, err := load()
	if err != nil {
		var zero T
		return zero, err
	}
	r.mu.Lock()
	r.cache[key] = v
	r.mu.Unlock()
	return v, nil
}

// Workflow はワークフロー定義を読み込む。
func (r *Repo) Workflow(id string) (*Flow, error) {
	return cached(r, "workflow:"+id, func() (*Flow, error) {
		d, err := r.Load(KindWorkflow, id)
		if err != nil {
			return nil, err
		}
		return DecodeFlow(d)
	})
}

// Step は再利用ステップ定義を読み込む。
func (r *Repo) Step(id string) (*Flow, error) {
	return cached(r, "step:"+id, func() (*Flow, error) {
		d, err := r.Load(KindStep, id)
		if err != nil {
			return nil, err
		}
		return DecodeFlow(d)
	})
}

// Worker はワーカー定義を読み込む。
func (r *Repo) Worker(id string) (*Worker, error) {
	return cached(r, "worker:"+id, func() (*Worker, error) {
		d, err := r.Load(KindWorker, id)
		if err != nil {
			return nil, err
		}
		return DecodeWorker(d)
	})
}

// Agent はエージェント定義を読み込む。
func (r *Repo) Agent(id string) (*Agent, error) {
	return cached(r, "agent:"+id, func() (*Agent, error) {
		d, err := r.Load(KindAgent, id)
		if err != nil {
			return nil, err
		}
		return DecodeAgent(d)
	})
}

// ReadPrompt は prompts のファイル（定義ディレクトリからの相対パス）を読む。定義ディレクトリの外は読まない。
func (r *Repo) ReadPrompt(rel string) (string, error) {
	clean, err := CleanRel(rel)
	if err != nil {
		return "", err
	}
	data, err := ReadFile(r.root, clean, MaxDefinitionBytes)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// CleanRel は定義ディレクトリからの相対パスを検査して正規化する（絶対パス・外を指すパスはエラー）。
func CleanRel(rel string) (string, error) {
	if rel == "" || path.IsAbs(rel) || strings.HasPrefix(rel, "~") {
		return "", fmt.Errorf("ファイル %q は定義ディレクトリからの相対パスにしてください", rel)
	}
	c := path.Clean(rel)
	if c == "." || c == ".." || strings.HasPrefix(c, "../") {
		return "", fmt.Errorf("ファイル %q が定義ディレクトリの外を指しています", rel)
	}
	return c, nil
}
