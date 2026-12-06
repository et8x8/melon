// Package glob は、変更許可パス（allowed_diff_paths）やモデル名の照合に使う glob を正規表現へ変換して照合する。
//
// `*` は `/` を含まない任意の文字列、`**` は `/` を含む任意の文字列（`**/` は 0 個以上のディレクトリ）、
// `?` は `/` 以外の 1 文字、`[...]` は文字クラス（`[!...]` は否定）、`{a,b}` は選択を表す。
// `.` で始まるファイル名にも `*` が一致する。
package glob

import (
	"regexp"
	"strings"
	"sync"
)

var cache sync.Map

// Compile は glob を正規表現にする。
func Compile(pattern string) (*regexp.Regexp, error) {
	if re, ok := cache.Load(pattern); ok {
		return re.(*regexp.Regexp), nil
	}
	re, err := regexp.Compile("^" + translate(pattern) + "$")
	if err != nil {
		return nil, err
	}
	cache.Store(pattern, re)
	return re, nil
}

// Match は name が pattern に一致するかを返す（不正な pattern は一致しない）。
func Match(pattern, name string) bool {
	re, err := Compile(pattern)
	if err != nil {
		return false
	}
	return re.MatchString(name)
}

func translate(p string) string {
	var b strings.Builder
	depth := 0
	for i := 0; i < len(p); i++ {
		c := p[i]
		switch c {
		case '*':
			if i+1 < len(p) && p[i+1] == '*' {
				atStart := i == 0 || p[i-1] == '/'
				j := i + 2
				if atStart && j < len(p) && p[j] == '/' {
					b.WriteString("(?:.*/)?")
					i = j
				} else if atStart && j == len(p) {
					b.WriteString(".*")
					i = j - 1
				} else {
					b.WriteString(".*")
					i = j - 1
				}
			} else {
				b.WriteString("[^/]*")
			}
		case '?':
			b.WriteString("[^/]")
		case '[':
			j := strings.IndexByte(p[i+1:], ']')
			if j < 0 {
				b.WriteString(`\[`)
				continue
			}
			class := p[i+1 : i+1+j]
			if strings.HasPrefix(class, "!") {
				class = "^" + class[1:]
			}
			b.WriteString("[" + strings.ReplaceAll(class, `\`, `\\`) + "]")
			i += j + 1
		case '{':
			depth++
			b.WriteString("(?:")
		case '}':
			if depth > 0 {
				depth--
				b.WriteString(")")
			} else {
				b.WriteString(`\}`)
			}
		case ',':
			if depth > 0 {
				b.WriteString("|")
			} else {
				b.WriteString(",")
			}
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	for ; depth > 0; depth-- {
		b.WriteString(")")
	}
	return b.String()
}
