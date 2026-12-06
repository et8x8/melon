package expr

import (
	"testing"

	"github.com/et8x8/melon/internal/value"
)

func TestEvaluate(t *testing.T) {
	ctx := map[string]any{
		"outputs": map[string]any{"ok": true, "count": float64(5), "name": "abc"},
		"steps":   map[string]any{"a-b": map[string]any{"stdout": "0"}},
		"sessions": map[string]any{"impl": map[string]any{
			"context_usage_percent": value.Lazy(func() any { return nil }),
			"idle_minutes":          float64(61),
		}},
	}
	cases := []struct {
		src  string
		want bool
	}{
		{"outputs.ok == true && outputs.count <= 10", true},
		{"outputs.ok == false", false},
		{"outputs.count > 4 && !(outputs.count >= 6)", true},
		{"outputs.count == '5'", true},
		{"steps['a-b'].stdout == '0'", true},
		{"steps.a-b.stdout == 0", true},
		{"outputs.missing > 1", false},
		{"sessions.impl.context_usage_percent >= 70 || sessions.impl.idle_minutes >= 60", true},
		{"contains(outputs.name, 'b') && startsWith(outputs.name, 'a') && endsWith(outputs.name, 'c')", true},
		{"len(outputs) == 3", true},
		{"coalesce(outputs.missing, null, 'x') == 'x'", true},
	}
	for _, c := range cases {
		v, err := Evaluate(c.src, ctx, false)
		if err != nil {
			t.Fatalf("%s: %v", c.src, err)
		}
		if Truthy(v) != c.want {
			t.Errorf("%s = %v, want %v", c.src, v, c.want)
		}
	}
}

func TestCheckRejectsInvalid(t *testing.T) {
	for _, src := range []string{"a ==", "foo(1)", "'unterminated", "a $ b"} {
		if err := Check(src); err == nil {
			t.Errorf("%q: エラーになるべき", src)
		}
	}
}

func TestInterpolate(t *testing.T) {
	ctx := map[string]any{"inputs": map[string]any{"n": float64(3), "s": "a'b c", "flag": false}}
	v, err := Interpolate("${inputs.n}", ctx, nil)
	if err != nil || v != float64(3) {
		t.Fatalf("単一の式は値のまま: %v %v", v, err)
	}
	s, err := InterpolateString("n=${inputs.n} $${HOME}", ctx, nil)
	if err != nil || s != "n=3 ${HOME}" {
		t.Fatalf("got %q %v", s, err)
	}
	s, err = InterpolateString("echo ${inputs.s}", ctx, ShellQuote)
	if err != nil || s != `echo 'a'\''b c'` {
		t.Fatalf("シェルクォート: %q %v", s, err)
	}
	if _, err := Interpolate("${inputs.missing}", ctx, nil); err == nil {
		t.Fatal("未定義参照はエラー")
	}
	if Truthy("false") || Truthy("0") || Truthy("") || !Truthy("yes") {
		t.Fatal("文字列の真偽判定")
	}
}
