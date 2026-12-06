package glob

import "testing"

func TestMatch(t *testing.T) {
	cases := []struct {
		pattern, name string
		want          bool
	}{
		{"**/*.go", "main.go", true},
		{"**/*.go", "a/b/c.go", true},
		{"**/*.go", "README.md", false},
		{"*.go", "a/b.go", false},
		{"go.mod", "go.mod", true},
		{"knowledge/**", "knowledge/raw/x.md", true},
		{"knowledge/**", "workers/x.yaml", false},
		{"**/testdata/**", "pkg/testdata/in.txt", true},
		{"claude-*", "claude-sonnet-5-5", true},
		{"*.{yaml,yml}", "a.yml", true},
		{"**", ".git/config", true},
		{"src/?.go", "src/a.go", true},
	}
	for _, c := range cases {
		if got := Match(c.pattern, c.name); got != c.want {
			t.Errorf("Match(%q, %q) = %v, want %v", c.pattern, c.name, got, c.want)
		}
	}
}
