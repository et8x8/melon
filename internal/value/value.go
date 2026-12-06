// Package value は、YAML・JSON から読んだ汎用の値（map[string]any・[]any・float64・string・bool・nil）を扱う補助関数を提供する。
//
// 定義ファイルと式言語は JSON 互換の値で扱う。数値はすべて float64 に揃え、YAML の整数と JSON の数値を同じものとして比べられるようにする。
package value

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
)

// Undefined は、参照先が存在しないことを表す（null とは区別する）。
type undefinedType struct{}

// Undefined は未定義の値。
var Undefined = undefinedType{}

// IsUndefined は v が未定義かを返す。
func IsUndefined(v any) bool {
	_, ok := v.(undefinedType)
	return ok
}

// Lazy は、参照されたときに初めて求める値（会話の記録を読むセッションの状態など）。
type Lazy func() any

// Resolve は、Lazy なら評価した値を返す。
func Resolve(v any) any {
	if f, ok := v.(Lazy); ok {
		return Resolve(f())
	}
	return v
}

// Normalize は YAML・JSON から読んだ値を、JSON 互換の型へ揃える（整数は float64、キーは文字列）。
func Normalize(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[k] = Normalize(e)
		}
		return out
	case map[any]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[fmt.Sprint(k)] = Normalize(e)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = Normalize(e)
		}
		return out
	case int:
		return float64(x)
	case int8:
		return float64(x)
	case int16:
		return float64(x)
	case int32:
		return float64(x)
	case int64:
		return float64(x)
	case uint:
		return float64(x)
	case uint8:
		return float64(x)
	case uint16:
		return float64(x)
	case uint32:
		return float64(x)
	case uint64:
		return float64(x)
	case float32:
		return float64(x)
	case json.Number:
		f, err := x.Float64()
		if err != nil {
			return x.String()
		}
		return f
	default:
		return v
	}
}

// IsMap は v が文字列キーのマッピングかを返す。
func IsMap(v any) bool {
	_, ok := v.(map[string]any)
	return ok
}

// AsMap は v をマッピングとして返す（違えば nil, false）。
func AsMap(v any) (map[string]any, bool) {
	m, ok := v.(map[string]any)
	return m, ok
}

// IsStringArray は v が文字列だけの配列かを返す。
func IsStringArray(v any) bool {
	a, ok := v.([]any)
	if !ok {
		return false
	}
	for _, e := range a {
		if _, ok := e.(string); !ok {
			return false
		}
	}
	return true
}

// Strings は文字列の配列を []string にする（文字列以外は除く）。
func Strings(v any) []string {
	a, _ := v.([]any)
	out := make([]string, 0, len(a))
	for _, e := range a {
		if s, ok := e.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// IsInteger は v が整数値の数値かを返す。
func IsInteger(v any) bool {
	f, ok := v.(float64)
	return ok && !math.IsInf(f, 0) && !math.IsNaN(f) && f == math.Trunc(f)
}

// FormatNumber は数値を文字列にする（整数値は小数点なし）。
func FormatNumber(f float64) string {
	if f == math.Trunc(f) && math.Abs(f) < 1e21 {
		return strconv.FormatFloat(f, 'f', -1, 64)
	}
	return strconv.FormatFloat(f, 'g', -1, 64)
}

// JSON は値を JSON 文字列にする（HTML 用のエスケープはしない）。indent が真なら 2 文字で字下げする。
func JSON(v any, indent bool) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if indent {
		enc.SetIndent("", "  ")
	}
	if err := enc.Encode(Plain(v)); err != nil {
		return fmt.Sprint(v)
	}
	return string(bytes.TrimRight(buf.Bytes(), "\n"))
}

// Plain は Lazy や未定義を取り除いた、JSON にできる値を返す。
func Plain(v any) any {
	v = Resolve(v)
	switch x := v.(type) {
	case undefinedType:
		return nil
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			if IsUndefined(e) {
				continue
			}
			out[k] = Plain(e)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = Plain(e)
		}
		return out
	default:
		return v
	}
}

// Stringify は値を文字列にする（null・未定義は空文字、オブジェクトは JSON）。
func Stringify(v any) string {
	v = Resolve(v)
	switch x := v.(type) {
	case nil, undefinedType:
		return ""
	case string:
		return x
	case float64:
		return FormatNumber(x)
	case bool:
		if x {
			return "true"
		}
		return "false"
	default:
		return JSON(x, true)
	}
}

// SortedKeys はマッピングのキーを並べて返す。
func SortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// DeepCopy は JSON 互換の値を複製する。
func DeepCopy(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[k] = DeepCopy(e)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = DeepCopy(e)
		}
		return out
	default:
		return v
	}
}

// FromStruct は構造体などを JSON 経由で汎用の値にする。
func FromStruct(v any) any {
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	var out any
	if err := json.Unmarshal(b, &out); err != nil {
		return nil
	}
	return out
}

// AsArray は v を配列として返す（違えば nil）。
func AsArray(v any) []any {
	a, _ := v.([]any)
	return a
}
