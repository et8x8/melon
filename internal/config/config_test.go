package config

import (
	"errors"
	"testing"
)

func TestResolveOrca(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	found := func(string) (string, error) { return "/usr/bin/orca-ide", nil }
	missing := func(string) (string, error) { return "", errors.New("no") }
	cases := []struct {
		conf, goos string
		env        map[string]string
		look       func(string) (string, error)
		want       string
	}{
		{"/x/orca", "linux", nil, missing, "/x/orca"},
		{"", "linux", map[string]string{"ORCA_CLI_COMMAND": "o"}, missing, "o"},
		{"", "darwin", map[string]string{"ORCA_DEV_REPO_ROOT": "/r"}, missing, "orca-dev"},
		{"", "darwin", nil, missing, "orca"},
		{"", "linux", nil, found, "orca-ide"},
		{"", "linux", map[string]string{"ORCA_TERMINAL_HANDLE": "h"}, missing, "orca"},
		{"", "linux", nil, missing, ""},
	}
	for _, c := range cases {
		got, err := resolveOrca(c.conf, env(c.env), c.goos, c.look)
		if got != c.want || (c.want == "" && err == nil) {
			t.Errorf("%+v: %q %v", c, got, err)
		}
	}
}

func TestNonoEnabled(t *testing.T) {
	base := "schema_version: 1\ndefaults: {max_steps: 1, worker_timeout_minutes: 1, command_timeout_seconds: 1}\n" +
		"orca: {environment: local, tui_idle_timeout_ms: 1, check_wait_ms: 1}\nknowledge: {curate_threshold: 1}\nprojects: {index_ttl_hours: 1}\nclis: {}\n"
	cases := []struct {
		nono    string
		enabled bool
		ok      bool
	}{
		{"nono: {command: nono}\n", true, true},
		{"nono: {enabled: true, command: nono}\n", true, true},
		{"nono: {enabled: false}\n", false, true},
		{"nono: {enabled: false, command: nono}\n", false, true},
		{"nono: {}\n", true, false},
		{"nono: {enabled: true}\n", true, false},
		{"nono: {enabled: \"false\", command: nono}\n", false, false},
		{"", true, false},
	}
	for _, c := range cases {
		cfg, err := Parse([]byte(base + c.nono))
		if (err == nil) != c.ok {
			t.Errorf("%q: %v", c.nono, err)
			continue
		}
		if err == nil && cfg.NonoEnabled() != c.enabled {
			t.Errorf("%q: NonoEnabled() = %v", c.nono, cfg.NonoEnabled())
		}
	}
}

func TestOrcaSandboxKeys(t *testing.T) {
	base := "schema_version: 1\ndefaults: {max_steps: 1, worker_timeout_minutes: 1, command_timeout_seconds: 1}\n" +
		"nono: {command: nono}\nknowledge: {curate_threshold: 1}\nprojects: {index_ttl_hours: 1}\nclis: {}\norca: {environment: local, tui_idle_timeout_ms: 1, check_wait_ms: 1, "
	for _, bad := range []string{"sandbox_read_paths: [/x]", "sandbox_read_paths: {linux: /x}", "runtime_file: 1"} {
		if _, err := Parse([]byte(base + bad + "}\n")); err == nil {
			t.Errorf("%s はエラーにするべき", bad)
		}
	}
	c, err := Parse([]byte(base + "runtime_file: /r.json, sandbox_read_paths: {darwin: [/d], linux: [/l]}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Orca.RuntimeFile != "/r.json" || len(c.OrcaSandboxReadPaths()) != 1 {
		t.Fatalf("%+v", c.Orca)
	}
}
