package launch

import (
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

//go:embed shim.sh.tmpl
var shimTemplate string

var commandRE = regexp.MustCompile(`^[A-Za-z0-9._+-]+$`)
var tokenRE = regexp.MustCompile(`^[A-Za-z0-9._:/=@+-]+$`)

// longAliases はコマンドごとのオプション別名（長いオプション → 短いオプション文字）。
var longAliases = map[string][][2]string{
	"rm": {{"--recursive", "r"}, {"--force", "f"}},
}

// shortAliases は短いオプション文字の別名（rm の -R は -r と同じ）。
var shortAliases = map[string][][2]string{
	"rm": {{"R", "r"}},
}

// PushDeniedScheme は push を遮断するための pushInsteadOf の置換先（存在しないプロトコル）。
const PushDeniedScheme = "push-denied-by-command-policy://"

type denyRule struct {
	denyAll bool
	rules   []string
}

// ParseDenyCommands は deny_commands をコマンドごとのルールにする。
func ParseDenyCommands(deny []string) (map[string]*denyRule, error) {
	out := map[string]*denyRule{}
	for _, raw := range deny {
		words := strings.Fields(raw)
		if len(words) == 0 || !commandRE.MatchString(words[0]) {
			return nil, fmt.Errorf("deny_commands %q のコマンド名が不正です", raw)
		}
		for _, t := range words[1:] {
			if !tokenRE.MatchString(t) {
				return nil, fmt.Errorf("deny_commands %q に使えない文字を含む語 %q があります", raw, t)
			}
		}
		e := out[words[0]]
		if e == nil {
			e = &denyRule{}
			out[words[0]] = e
		}
		if len(words) == 1 {
			e.denyAll = true
		} else {
			e.rules = append(e.rules, strings.Join(words[1:], " "))
		}
	}
	return out, nil
}

func renderShim(cmd string, r *denyRule) string {
	var la []string
	for _, a := range longAliases[cmd] {
		la = append(la, fmt.Sprintf(`        %s) SHORTS="${SHORTS}%s" ;;`, a[0], a[1]))
	}
	longs := strings.Join(la, "\n")
	if longs == "" {
		longs = "        *) ;;"
	}
	var sa []string
	for _, a := range shortAliases[cmd] {
		sa = append(sa, fmt.Sprintf(`case $SHORTS in *%s*) SHORTS="${SHORTS}%s" ;; esac`, a[0], a[1]))
	}
	isGit, denyAll := "0", "0"
	if cmd == "git" {
		isGit = "1"
	}
	if r.denyAll {
		denyAll = "1"
	}
	return strings.NewReplacer(
		"@@SHIM_NAME@@", cmd,
		"@@IS_GIT@@", isGit,
		"@@RULES@@", strings.Join(r.rules, "\n"),
		"@@DENY_ALL@@", denyAll,
		"@@LONG_ALIASES@@", longs,
		"@@SHORT_ALIASES@@", strings.Join(sa, "\n"),
	).Replace(shimTemplate)
}

// Shims は生成した shim。
type Shims struct {
	Dir      string
	Commands []string
	// Env はサンドボックス内プロセスへ渡す環境変数（Git 設定層）。
	Env map[string]string
}

// BuildShims は deny_commands から shim を outDir に生成する。
// `git push` を禁止する場合は、shim を迂回した呼び出し（絶対パス実行など）にも効くよう
// Git 設定（pushInsteadOf）で全 URL への push を存在しないプロトコルへ書き換える。
func BuildShims(deny []string, outDir string) (*Shims, error) {
	rules, err := ParseDenyCommands(deny)
	if err != nil {
		return nil, err
	}
	if err := os.RemoveAll(outDir); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return nil, err
	}
	s := &Shims{Dir: outDir, Env: map[string]string{}}
	for cmd, r := range rules {
		f := filepath.Join(outDir, cmd)
		if err := os.WriteFile(f, []byte(renderShim(cmd, r)), 0o755); err != nil {
			return nil, err
		}
		if err := os.Chmod(f, 0o755); err != nil {
			return nil, err
		}
		s.Commands = append(s.Commands, cmd)
	}
	sort.Strings(s.Commands)
	if g := rules["git"]; g != nil {
		push := g.denyAll
		for _, r := range g.rules {
			if strings.Fields(r)[0] == "push" {
				push = true
			}
		}
		if push {
			s.Env["GIT_CONFIG_COUNT"] = "1"
			s.Env["GIT_CONFIG_KEY_0"] = "url." + PushDeniedScheme + ".pushInsteadOf"
			s.Env["GIT_CONFIG_VALUE_0"] = ""
		}
	}
	return s, nil
}
