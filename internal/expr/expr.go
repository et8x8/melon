// Package expr は、遷移条件とテンプレートに使う小さな式言語（任意コードを実行しない安全な実装）を提供する。
//
// 対応する構文:
//
//	リテラル : 数値、'文字列' / "文字列"、true、false、null
//	参照     : outputs.no_duplicate_logic、steps.impl.outputs.x、inputs.task_spec、steps.a["b"]
//	演算子   : ! && || == != < <= > >= （括弧でグループ化）
//	関数     : contains(a, b) / len(a) / startsWith(a, b) / endsWith(a, b) / coalesce(a, b, ...)
//	           （関数の引数では未定義参照をエラーにせず未定義として扱う）
//
// テンプレート `${式}` は文字列中に埋め込める。`$${...}` は展開せず `${...}` のまま残す（シェルの変数展開用）。
package expr

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/et8x8/melon/internal/value"
)

// Error は式の構文・評価のエラー。
type Error struct{ msg string }

func (e *Error) Error() string { return e.msg }

func errorf(format string, a ...any) error { return &Error{msg: fmt.Sprintf(format, a...)} }

type tokKind int

const (
	tNum tokKind = iota
	tStr
	tIdent
	tOp
	tEOF
)

type token struct {
	k tokKind
	s string
	n float64
}

var operators = []string{"&&", "||", "==", "!=", "<=", ">=", "<", ">", "!", "(", ")", ".", "[", "]", ","}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }
func isIdentStart(c byte) bool {
	return c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}
func isIdentPart(c byte) bool { return isIdentStart(c) || isDigit(c) || c == '-' }

func tokenize(src string) ([]token, error) {
	var out []token
	i := 0
	for i < len(src) {
		c := src[i]
		if c == ' ' || c == '\t' || c == '\n' || c == '\r' {
			i++
			continue
		}
		if isDigit(c) || (c == '-' && i+1 < len(src) && isDigit(src[i+1])) {
			j := i + 1
			for j < len(src) && (isDigit(src[j]) || src[j] == '.') {
				j++
			}
			f, err := strconv.ParseFloat(src[i:j], 64)
			if err != nil {
				return nil, errorf("数値を解釈できません: %s", src)
			}
			out = append(out, token{k: tNum, n: f})
			i = j
			continue
		}
		if c == '"' || c == '\'' {
			j := i + 1
			var b strings.Builder
			closed := false
			for j < len(src) {
				if src[j] == c {
					closed = true
					break
				}
				if src[j] == '\\' && j+1 < len(src) {
					switch src[j+1] {
					case 'n':
						b.WriteByte('\n')
					case 't':
						b.WriteByte('\t')
					default:
						b.WriteByte(src[j+1])
					}
					j += 2
					continue
				}
				b.WriteByte(src[j])
				j++
			}
			if !closed {
				return nil, errorf("文字列が閉じられていません: %s", src)
			}
			out = append(out, token{k: tStr, s: b.String()})
			i = j + 1
			continue
		}
		if isIdentStart(c) {
			j := i + 1
			for j < len(src) && isIdentPart(src[j]) {
				j++
			}
			out = append(out, token{k: tIdent, s: src[i:j]})
			i = j
			continue
		}
		matched := false
		for _, op := range operators {
			if strings.HasPrefix(src[i:], op) {
				out = append(out, token{k: tOp, s: op})
				i += len(op)
				matched = true
				break
			}
		}
		if !matched {
			return nil, errorf("式に使えない文字 %q があります: %s", string(c), src)
		}
	}
	out = append(out, token{k: tEOF})
	return out, nil
}

type nodeKind int

const (
	nLit nodeKind = iota
	nPath
	nNot
	nBin
	nCall
)

type node struct {
	k     nodeKind
	lit   any
	parts []string
	op    string
	l, r  *node
	name  string
	args  []*node
}

type parser struct {
	toks []token
	pos  int
	src  string
}

func (p *parser) peek() token { return p.toks[p.pos] }
func (p *parser) next() token {
	t := p.toks[p.pos]
	p.pos++
	return t
}
func (p *parser) isOp(v string) bool {
	t := p.peek()
	return t.k == tOp && t.s == v
}
func (p *parser) expectOp(v string) error {
	if !p.isOp(v) {
		return errorf("%q が必要です: %s", v, p.src)
	}
	p.pos++
	return nil
}

func (p *parser) parse() (*node, error) {
	n, err := p.or()
	if err != nil {
		return nil, err
	}
	if p.peek().k != tEOF {
		return nil, errorf("式の末尾に余分な字句があります: %s", p.src)
	}
	return n, nil
}

func (p *parser) or() (*node, error) {
	l, err := p.and()
	if err != nil {
		return nil, err
	}
	for p.isOp("||") {
		p.pos++
		r, err := p.and()
		if err != nil {
			return nil, err
		}
		l = &node{k: nBin, op: "||", l: l, r: r}
	}
	return l, nil
}

func (p *parser) and() (*node, error) {
	l, err := p.not()
	if err != nil {
		return nil, err
	}
	for p.isOp("&&") {
		p.pos++
		r, err := p.not()
		if err != nil {
			return nil, err
		}
		l = &node{k: nBin, op: "&&", l: l, r: r}
	}
	return l, nil
}

func (p *parser) not() (*node, error) {
	if p.isOp("!") {
		p.pos++
		e, err := p.not()
		if err != nil {
			return nil, err
		}
		return &node{k: nNot, l: e}, nil
	}
	return p.cmp()
}

func (p *parser) cmp() (*node, error) {
	l, err := p.primary()
	if err != nil {
		return nil, err
	}
	t := p.peek()
	if t.k == tOp {
		switch t.s {
		case "==", "!=", "<", "<=", ">", ">=":
			p.pos++
			r, err := p.primary()
			if err != nil {
				return nil, err
			}
			return &node{k: nBin, op: t.s, l: l, r: r}, nil
		}
	}
	return l, nil
}

func (p *parser) primary() (*node, error) {
	t := p.next()
	switch t.k {
	case tNum:
		return &node{k: nLit, lit: t.n}, nil
	case tStr:
		return &node{k: nLit, lit: t.s}, nil
	case tOp:
		if t.s == "(" {
			e, err := p.or()
			if err != nil {
				return nil, err
			}
			if err := p.expectOp(")"); err != nil {
				return nil, err
			}
			return e, nil
		}
	case tIdent:
		switch t.s {
		case "true":
			return &node{k: nLit, lit: true}, nil
		case "false":
			return &node{k: nLit, lit: false}, nil
		case "null":
			return &node{k: nLit, lit: nil}, nil
		}
		if p.isOp("(") {
			p.pos++
			var args []*node
			if !p.isOp(")") {
				a, err := p.or()
				if err != nil {
					return nil, err
				}
				args = append(args, a)
				for p.isOp(",") {
					p.pos++
					a, err := p.or()
					if err != nil {
						return nil, err
					}
					args = append(args, a)
				}
			}
			if err := p.expectOp(")"); err != nil {
				return nil, err
			}
			switch t.s {
			case "coalesce", "contains", "len", "startsWith", "endsWith":
			default:
				return nil, errorf("未知の関数です: %s", t.s)
			}
			return &node{k: nCall, name: t.s, args: args}, nil
		}
		parts := []string{t.s}
		for {
			if p.isOp(".") {
				p.pos++
				n := p.next()
				switch n.k {
				case tIdent:
					parts = append(parts, n.s)
				case tNum:
					parts = append(parts, value.FormatNumber(n.n))
				default:
					return nil, errorf("\".\" の後に名前が必要です: %s", p.src)
				}
			} else if p.isOp("[") {
				p.pos++
				n := p.next()
				switch n.k {
				case tStr:
					parts = append(parts, n.s)
				case tNum:
					parts = append(parts, value.FormatNumber(n.n))
				default:
					return nil, errorf("[] の中は文字列か数値です: %s", p.src)
				}
				if err := p.expectOp("]"); err != nil {
					return nil, err
				}
			} else {
				break
			}
		}
		return &node{k: nPath, parts: parts}, nil
	}
	return nil, errorf("式を解釈できません: %s", p.src)
}

// Truthy は値の真偽を判定する。文字列の "false" / "0" / "no" / "off" / "" も偽とみなす（CLI 入力は文字列で届くため）。
func Truthy(v any) bool {
	v = value.Resolve(v)
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case float64:
		return x != 0 && !math.IsNaN(x)
	case string:
		s := strings.ToLower(strings.TrimSpace(x))
		return s != "" && s != "false" && s != "0" && s != "no" && s != "off"
	default:
		return !value.IsUndefined(v)
	}
}

func asNumber(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case string:
		s := strings.TrimSpace(x)
		if s == "" {
			return 0, false
		}
		f, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return 0, false
		}
		return f, true
	}
	return 0, false
}

func isNullish(v any) bool { return v == nil || value.IsUndefined(v) }

func looseEquals(a, b any) bool {
	a, b = value.Resolve(a), value.Resolve(b)
	if isNullish(a) || isNullish(b) {
		return isNullish(a) && isNullish(b)
	}
	_, ab := a.(bool)
	_, bb := b.(bool)
	if ab || bb {
		toBool := func(x any) (bool, bool) {
			switch y := x.(type) {
			case bool:
				return y, true
			case string:
				if y == "true" {
					return true, true
				}
				if y == "false" {
					return false, true
				}
			}
			return false, false
		}
		x, okx := toBool(a)
		y, oky := toBool(b)
		return okx && oky && x == y
	}
	na, oka := asNumber(a)
	nb, okb := asNumber(b)
	if oka && okb {
		return na == nb
	}
	_, am := a.(map[string]any)
	_, bm := b.(map[string]any)
	_, aa := a.([]any)
	_, ba := b.([]any)
	if am || bm || aa || ba {
		return value.JSON(a, false) == value.JSON(b, false)
	}
	return value.Stringify(a) == value.Stringify(b)
}

// LookupPath は ctx から parts の順にたどった値を返す（なければ value.Undefined）。
func LookupPath(ctx any, parts []string) any {
	cur := value.Resolve(ctx)
	for _, p := range parts {
		m, ok := cur.(map[string]any)
		if !ok {
			return value.Undefined
		}
		v, ok := m[p]
		if !ok {
			return value.Undefined
		}
		cur = value.Resolve(v)
	}
	return cur
}

func evalNode(n *node, ctx any, strict bool) (any, error) {
	switch n.k {
	case nLit:
		return n.lit, nil
	case nPath:
		v := LookupPath(ctx, n.parts)
		if value.IsUndefined(v) && strict {
			return nil, errorf("未定義の値を参照しています: %s", strings.Join(n.parts, "."))
		}
		return v, nil
	case nNot:
		v, err := evalNode(n.l, ctx, strict)
		if err != nil {
			return nil, err
		}
		return !Truthy(v), nil
	case nCall:
		args := make([]any, len(n.args))
		for i, a := range n.args {
			v, err := evalNode(a, ctx, false)
			if err != nil {
				return nil, err
			}
			args[i] = v
		}
		arg := func(i int) any {
			if i < len(args) {
				return args[i]
			}
			return value.Undefined
		}
		switch n.name {
		case "coalesce":
			for _, a := range args {
				if !isNullish(a) {
					return a, nil
				}
			}
			return nil, nil
		case "contains":
			hay, needle := arg(0), arg(1)
			if arr, ok := hay.([]any); ok {
				for _, x := range arr {
					if looseEquals(x, needle) {
						return true, nil
					}
				}
				return false, nil
			}
			return strings.Contains(value.Stringify(hay), value.Stringify(needle)), nil
		case "len":
			switch x := arg(0).(type) {
			case []any:
				return float64(len(x)), nil
			case string:
				return float64(len([]rune(x))), nil
			case map[string]any:
				return float64(len(x)), nil
			}
			return float64(0), nil
		case "startsWith":
			return strings.HasPrefix(value.Stringify(arg(0)), value.Stringify(arg(1))), nil
		case "endsWith":
			return strings.HasSuffix(value.Stringify(arg(0)), value.Stringify(arg(1))), nil
		}
		return nil, errorf("未知の関数です: %s", n.name)
	case nBin:
		if n.op == "&&" || n.op == "||" {
			l, err := evalNode(n.l, ctx, strict)
			if err != nil {
				return nil, err
			}
			lt := Truthy(l)
			if n.op == "&&" && !lt {
				return false, nil
			}
			if n.op == "||" && lt {
				return true, nil
			}
			r, err := evalNode(n.r, ctx, strict)
			if err != nil {
				return nil, err
			}
			return Truthy(r), nil
		}
		l, err := evalNode(n.l, ctx, strict)
		if err != nil {
			return nil, err
		}
		r, err := evalNode(n.r, ctx, strict)
		if err != nil {
			return nil, err
		}
		switch n.op {
		case "==":
			return looseEquals(l, r), nil
		case "!=":
			return !looseEquals(l, r), nil
		}
		nl, okl := asNumber(value.Resolve(l))
		nr, okr := asNumber(value.Resolve(r))
		if !okl || !okr {
			// 数値でなければ比較は偽（未定義値との比較で誤って真にならないようにする）
			return false, nil
		}
		switch n.op {
		case "<":
			return nl < nr, nil
		case "<=":
			return nl <= nr, nil
		case ">":
			return nl > nr, nil
		default:
			return nl >= nr, nil
		}
	}
	return nil, errorf("式を評価できません")
}

var parseCache sync.Map

func parse(src string) (*node, error) {
	if n, ok := parseCache.Load(src); ok {
		return n.(*node), nil
	}
	toks, err := tokenize(src)
	if err != nil {
		return nil, err
	}
	p := &parser{toks: toks, src: src}
	n, err := p.parse()
	if err != nil {
		return nil, err
	}
	parseCache.Store(src, n)
	return n, nil
}

// Check は式の構文だけを検査する。
func Check(src string) error {
	_, err := parse(src)
	return err
}

// Evaluate は式を評価する。条件式では未定義参照を未定義として扱う。strict なら未定義参照をエラーにする。
func Evaluate(src string, ctx any, strict bool) (any, error) {
	n, err := parse(src)
	if err != nil {
		return nil, err
	}
	return evalNode(n, ctx, strict)
}

var templateRE = regexp.MustCompile(`(\$?)\$\{([^}]*)\}`)
var wholeRE = regexp.MustCompile(`^\$\{([^}]*)\}$`)

// TemplateExpressions はテンプレート中の `${式}` をすべて取り出す。
func TemplateExpressions(template string) []string {
	var out []string
	for _, m := range templateRE.FindAllStringSubmatch(template, -1) {
		if m[1] == "$" {
			continue
		}
		out = append(out, strings.TrimSpace(m[2]))
	}
	return out
}

// Interpolate はテンプレートを展開する。テンプレート全体が単一の `${式}` で quote がなければ値をそのまま返す。
// 未定義参照はエラーにする（空文字で黙って進めると危険なため）。quote を渡すと埋め込み値をその関数で変換する。
func Interpolate(template any, ctx any, quote func(string) string) (any, error) {
	s, ok := template.(string)
	if !ok {
		return template, nil
	}
	if quote == nil {
		if m := wholeRE.FindStringSubmatch(strings.TrimSpace(s)); m != nil {
			v, err := Evaluate(strings.TrimSpace(m[1]), ctx, true)
			if err != nil {
				return nil, err
			}
			return value.Resolve(v), nil
		}
	}
	var firstErr error
	out := templateRE.ReplaceAllStringFunc(s, func(match string) string {
		m := templateRE.FindStringSubmatch(match)
		if m[1] == "$" {
			return "${" + m[2] + "}"
		}
		v, err := Evaluate(strings.TrimSpace(m[2]), ctx, true)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			return ""
		}
		str := value.Stringify(v)
		if quote != nil {
			return quote(str)
		}
		return str
	})
	if firstErr != nil {
		return nil, firstErr
	}
	return out, nil
}

// InterpolateString はテンプレートを必ず文字列として展開する。
func InterpolateString(template string, ctx any, quote func(string) string) (string, error) {
	v, err := Interpolate(template, ctx, quote)
	if err != nil {
		return "", err
	}
	return value.Stringify(v), nil
}

// InterpolateDeep はオブジェクト内の文字列値を再帰的に展開する。
func InterpolateDeep(v any, ctx any) (any, error) {
	switch x := v.(type) {
	case string:
		return Interpolate(x, ctx, nil)
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			r, err := InterpolateDeep(e, ctx)
			if err != nil {
				return nil, err
			}
			out[i] = r
		}
		return out, nil
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			r, err := InterpolateDeep(e, ctx)
			if err != nil {
				return nil, err
			}
			out[k] = r
		}
		return out, nil
	}
	return v, nil
}

var safeShellRE = regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./-]+$`)

// ShellQuote は POSIX シェル用にシングルクォートする。
func ShellQuote(s string) string {
	if s == "" {
		return "''"
	}
	if safeShellRE.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
