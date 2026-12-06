// Package config は、運用定義ディレクトリ直下の config.yaml（schema_version・Orca / nono / CLI アダプタ設定）を読み込む。
//
// バイナリ側には既定値を持たず、config.yaml に書かれた値だけを使う（既定値は yesand init の雛形に書き出す）。
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/et8x8/melon/internal/defs"
	"github.com/et8x8/melon/internal/glob"
	"github.com/et8x8/melon/internal/value"
)

// SchemaVersion は、このバイナリが扱う config.yaml の schema_version。
const SchemaVersion = 1

// FileName は設定ファイル名。
const FileName = "config.yaml"

// CopySpec は隔離設定ディレクトリへ複製するファイル。
type CopySpec struct {
	From string `json:"from"`
	To   string `json:"to"`
	Env  string `json:"env,omitempty"`
}

// TrustSpec は隔離設定ディレクトリの設定ファイルで作業 worktree を信頼済みにする方法。
type TrustSpec struct {
	// Format は claude-json か codex-toml。
	Format string `json:"format"`
	File   string `json:"file"`
	Env    string `json:"env,omitempty"`
}

// IsolatedConfig は CLI の設定ディレクトリの隔離方法。
type IsolatedConfig struct {
	Env            []string   `json:"env"`
	Copy           []CopySpec `json:"copy,omitempty"`
	TrustWorkspace *TrustSpec `json:"trust_workspace,omitempty"`
}

// CLIAdapter はエージェント CLI ごとの起動引数の変換（CLI アダプタ）。
type CLIAdapter struct {
	Command                 string             `json:"command"`
	Args                    []string           `json:"args,omitempty"`
	ModelArgs               []string           `json:"model_args,omitempty"`
	EffortArgs              []string           `json:"effort_args,omitempty"`
	EffortValues            []string           `json:"effort_values,omitempty"`
	EffortUnsupportedModels []string           `json:"effort_unsupported_models,omitempty"`
	ResumeArgs              []string           `json:"resume_args,omitempty"`
	SessionIDArgs           []string           `json:"session_id_args,omitempty"`
	SessionLog              string             `json:"session_log,omitempty"`
	ContextWindows          map[string]float64 `json:"context_windows,omitempty"`
	NonoExtends             []string           `json:"nono_extends,omitempty"`
	ReadPaths               []string           `json:"read_paths,omitempty"`
	WritePaths              []string           `json:"write_paths,omitempty"`
	NetworkDomains          []string           `json:"network_domains,omitempty"`
	PassEnv                 []string           `json:"pass_env,omitempty"`
	Credentials             []string           `json:"credentials,omitempty"`
	UnavailablePatterns     []string           `json:"unavailable_patterns,omitempty"`
	IsolatedConfig          *IsolatedConfig    `json:"isolated_config,omitempty"`
}

// ResumeNeedsID は会話の再開に会話の ID が必要か。
func (a *CLIAdapter) ResumeNeedsID() bool {
	for _, s := range a.ResumeArgs {
		if strings.Contains(s, "{session_id}") {
			return true
		}
	}
	return false
}

// Config は config.yaml の内容。
type Config struct {
	SchemaVersion int `json:"schema_version"`
	Defaults      struct {
		MaxSteps              int `json:"max_steps"`
		WorkerTimeoutMinutes  int `json:"worker_timeout_minutes"`
		CommandTimeoutSeconds int `json:"command_timeout_seconds"`
	} `json:"defaults"`
	Orca struct {
		Command          string `json:"command,omitempty"`
		Environment      string `json:"environment"`
		TUIIdleTimeoutMS int    `json:"tui_idle_timeout_ms"`
		CheckWaitMS      int    `json:"check_wait_ms"`
		// SandboxReadPaths はサンドボックス内から orca CLI を使うための読み取り許可（OS 名 → パス。runtime.GOOS で引く）。
		SandboxReadPaths map[string][]string `json:"sandbox_read_paths,omitempty"`
		// RuntimeFile は Orca の制御ソケットの場所を記した orca-runtime.json。ワーカーの起動時にここから
		// unix ソケットの endpoint を読み、そのソケットだけを許可する（ディレクトリ単位の許可は Linux で再帰的な読み取り許可になるため）。
		RuntimeFile   string   `json:"runtime_file,omitempty"`
		WorkerPassEnv []string `json:"worker_pass_env,omitempty"`
	} `json:"orca"`
	Nono struct {
		// Enabled は nono でワーカー・サンドボックス付き command をラップするか（省略時は true）。
		// false はカーネルサンドボックスが使えない環境（Docker コンテナ等）向けで、コンテナ境界を外側の隔離層として運用する。
		Enabled   *bool    `json:"enabled,omitempty"`
		Command   string   `json:"command"`
		ExtraArgs []string `json:"extra_args,omitempty"`
	} `json:"nono"`
	Knowledge struct {
		CurateThreshold int `json:"curate_threshold"`
	} `json:"knowledge"`
	Projects struct {
		// IndexTTLHours は対象プロジェクトの要約インデックスの有効期間（時間）。これを過ぎた要約は更新が必要（stale）とみなす。
		IndexTTLHours int `json:"index_ttl_hours"`
	} `json:"projects"`
	CLIs map[string]*CLIAdapter `json:"clis"`
}

// required は config.yaml に必ず書く項目（バイナリに既定値を持たないため）。
var required = [][]string{
	{"defaults", "max_steps"},
	{"defaults", "worker_timeout_minutes"},
	{"defaults", "command_timeout_seconds"},
	{"orca", "environment"},
	{"orca", "tui_idle_timeout_ms"},
	{"orca", "check_wait_ms"},
	{"nono"},
	{"knowledge", "curate_threshold"},
	{"projects", "index_ttl_hours"},
	{"clis"},
}

// ErrNotFound は config.yaml がないことを表す。
var ErrNotFound = errors.New("config.yaml がありません")

// Load は root（定義ディレクトリ、または定義スナップショット）の config.yaml を読み、schema_version と必須項目を検査する。
func Load(root *os.Root) (*Config, error) {
	data, err := defs.ReadFile(root, FileName, 1024*1024)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("%w（yesand init で運用定義ディレクトリを作るか、--dir / YESAND_DIR で指定してください）", ErrNotFound)
		}
		return nil, fmt.Errorf("%s: %w", FileName, err)
	}
	return Parse(data)
}

// Parse は config.yaml の内容を読み、schema_version と必須項目を検査する。
func Parse(data []byte) (*Config, error) {
	v, err := defs.ParseYAML(data)
	if err != nil {
		return nil, fmt.Errorf("%s: YAML 構文エラー: %v", FileName, err)
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s: マッピングで書いてください", FileName)
	}
	var raw struct {
		SchemaVersion yaml.Node `yaml:"schema_version"`
	}
	if err := yaml.Unmarshal(data, &raw); err == nil && raw.SchemaVersion.Kind != 0 && raw.SchemaVersion.ShortTag() != "!!int" {
		return nil, fmt.Errorf("%s: schema_version は整数で書いてください（このバイナリは schema_version: %d に対応しています）", FileName, SchemaVersion)
	}
	sv, ok := m["schema_version"]
	if !ok {
		return nil, fmt.Errorf("%s: schema_version がありません（このバイナリは schema_version: %d に対応しています）", FileName, SchemaVersion)
	}
	if !value.IsInteger(sv) || int(sv.(float64)) != SchemaVersion {
		return nil, fmt.Errorf("%s: schema_version %s にこのバイナリは対応していません（対応: %d）", FileName, value.Stringify(sv), SchemaVersion)
	}
	var missing []string
	for _, p := range required {
		var cur any = m
		for _, k := range p {
			mm, ok := cur.(map[string]any)
			if !ok {
				cur = nil
				break
			}
			cur, ok = mm[k]
			if !ok {
				cur = nil
				break
			}
		}
		if cur == nil {
			missing = append(missing, strings.Join(p, "."))
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("%s: 必須の項目がありません: %s", FileName, strings.Join(missing, ", "))
	}
	if om, _ := m["orca"].(map[string]any); om != nil {
		if v, ok := om["sandbox_read_paths"]; ok && v != nil {
			mm, isMap := v.(map[string]any)
			if !isMap {
				return nil, fmt.Errorf("%s: orca.sandbox_read_paths は OS 別のマッピング（例: {darwin: [...], linux: [...]}）で書いてください", FileName)
			}
			for goos, list := range mm {
				if !value.IsStringArray(list) {
					return nil, fmt.Errorf("%s: orca.sandbox_read_paths.%s は文字列の配列です", FileName, goos)
				}
			}
		}
		if v, ok := om["runtime_file"]; ok && v != nil {
			if _, isStr := v.(string); !isStr {
				return nil, fmt.Errorf("%s: orca.runtime_file は文字列です", FileName)
			}
		}
	}
	b, _ := json.Marshal(m)
	c := &Config{}
	if err := json.Unmarshal(b, c); err != nil {
		return nil, fmt.Errorf("%s: 形式が不正です: %v", FileName, err)
	}
	if c.CLIs == nil {
		c.CLIs = map[string]*CLIAdapter{}
	}
	for name, a := range c.CLIs {
		if a == nil || a.Command == "" {
			return nil, fmt.Errorf("%s: clis.%s.command がありません", FileName, name)
		}
	}
	if c.Defaults.MaxSteps <= 0 || c.Defaults.WorkerTimeoutMinutes <= 0 || c.Defaults.CommandTimeoutSeconds <= 0 {
		return nil, fmt.Errorf("%s: defaults の上限・タイムアウトは 1 以上にしてください", FileName)
	}
	if c.Projects.IndexTTLHours <= 0 {
		return nil, fmt.Errorf("%s: projects.index_ttl_hours は 1 以上にしてください", FileName)
	}
	if c.Orca.TUIIdleTimeoutMS <= 0 || c.Orca.CheckWaitMS <= 0 {
		return nil, fmt.Errorf("%s: orca.tui_idle_timeout_ms と orca.check_wait_ms は 1 以上にしてください", FileName)
	}
	if nm, _ := m["nono"].(map[string]any); nm == nil {
		return nil, fmt.Errorf("%s: nono はマッピングで書いてください", FileName)
	} else if v, ok := nm["enabled"]; ok {
		if _, isBool := v.(bool); !isBool {
			return nil, fmt.Errorf("%s: nono.enabled は true / false で書いてください", FileName)
		}
	}
	if c.NonoEnabled() && c.Nono.Command == "" {
		return nil, fmt.Errorf("%s: nono.enabled が true のときは nono.command が必要です", FileName)
	}
	return c, nil
}

// OrcaSandboxReadPaths は、この OS でサンドボックス内から orca CLI を使うための読み取り許可。
func (c *Config) OrcaSandboxReadPaths() []string {
	return c.Orca.SandboxReadPaths[runtime.GOOS]
}

// NonoEnabled は nono でラップするか（nono.enabled の省略時は true）。
func (c *Config) NonoEnabled() bool {
	return c.Nono.Enabled == nil || *c.Nono.Enabled
}

// OrcaCommand は orca CLI の実行ファイルを解決する。
// config.yaml の orca.command → 環境変数 ORCA_CLI_COMMAND → Orca の開発版（ORCA_DEV_REPO_ROOT）なら orca-dev →
// Linux では orca-ide（PATH にあれば）。なければ、Orca が管理するターミナルの中（ORCA_TERMINAL_HANDLE か ORCA_WORKSPACE_ID がある）に限って orca →
// それ以外の OS では orca。Linux の orca は画面読み上げソフト（GNOME Orca）と衝突するため、管理外では使わない。
func (c *Config) OrcaCommand() (string, error) {
	return resolveOrca(c.Orca.Command, os.Getenv, runtime.GOOS, exec.LookPath)
}

func resolveOrca(configured string, getenv func(string) string, goos string, lookPath func(string) (string, error)) (string, error) {
	if configured != "" {
		return configured, nil
	}
	if v := getenv("ORCA_CLI_COMMAND"); v != "" {
		return v, nil
	}
	if getenv("ORCA_DEV_REPO_ROOT") != "" {
		return "orca-dev", nil
	}
	if goos != "linux" {
		return "orca", nil
	}
	if _, err := lookPath("orca-ide"); err == nil {
		return "orca-ide", nil
	}
	if getenv("ORCA_TERMINAL_HANDLE") != "" || getenv("ORCA_WORKSPACE_ID") != "" {
		return "orca", nil
	}
	return "", errors.New("Linux で Orca の CLI（orca-ide）が見つかりません。Orca が管理するターミナルの外では orca を使わないため、config.yaml の orca.command か環境変数 ORCA_CLI_COMMAND で指定してください")
}

// EffortSupport は effort が対象 CLI・モデルで使えるかを判定し、使えなければ理由を返す（使えれば空文字）。
func (a *CLIAdapter) EffortSupport(model, effort string) string {
	if len(a.EffortArgs) == 0 {
		return fmt.Sprintf("CLI %q は effort 指定に非対応です", a.Command)
	}
	if len(a.EffortValues) > 0 {
		ok := false
		for _, v := range a.EffortValues {
			if v == effort {
				ok = true
				break
			}
		}
		if !ok {
			return fmt.Sprintf("effort %q は CLI %q で使えません（使える値: %s）", effort, a.Command, strings.Join(a.EffortValues, ", "))
		}
	}
	if model != "" {
		for _, g := range a.EffortUnsupportedModels {
			if glob.Match(g, model) {
				return fmt.Sprintf("モデル %q は effort 指定に非対応です", model)
			}
		}
	}
	return ""
}
