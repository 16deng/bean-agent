package workspace

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInitConfigFields(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	repo, dir := t.TempDir(), t.TempDir()
	for _, args := range [][]string{
		{"init", "--template=", "-q"},
		{"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "--allow-empty", "-qm", "base"},
	} {
		if _, err := git(t.Context(), repo, nil, args...); err != nil {
			t.Fatal(err)
		}
	}
	state, file := filepath.Join(dir, "state"), filepath.Join(dir, "config.json")
	initConfig := func(t *testing.T, data string) error {
		t.Helper()
		if err := os.WriteFile(file, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		return Command([]string{"--state", state, "init", repo, file}, nil, io.Discard, io.Discard)
	}
	const valid = `{"Main":"dev","reviewer":"audit",
		"AGENTS":{"dev":{"Kind":"codex"},"audit":{"kind":"codex"}},
		"checks":{"dev":{"Argv":["true","true"]}}}`
	for _, tc := range []struct{ name, data, first, second string }{
		{"top-level", `{"Main":"hidden",` + valid[1:], `"Main"`, `"Main"`},
		{"escape", `{
			"main":"中文",
			"ma\u0069n":"hidden"}`, `"main"`, `"ma\u0069n"`},
		{"merged maps", `{"agents":{"a":{}},"AGENTS":{"b":{}}}`, `"agents"`, `"AGENTS"`},
		{"agent name", `{"Agents":{"private":{},"priv\u0061te":{}}}`, `"private"`, `"priv\u0061te"`},
		{"check name", `{"checks":{"test":{},"test":{}}}`, `"test"`, `"test"`},
		{"agent field", `{"agents":{"dev":{"kind":"hidden","\u212aIND":"codex"}}}`, `"kind"`, `"\u212aIND"`},
		{"check field", `{"checks":{"dev":{"argv":null,"ARGV":["hidden"]}}}`, `"argv"`, `"ARGV"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first := strings.Index(tc.data, tc.first) + len(tc.first)
			second := strings.LastIndex(tc.data, tc.second) + len(tc.second)
			want := fmt.Sprintf("invalid workspace configuration: duplicate field ending at byte %d (line %d), first at byte %d (line %d). Keep only one occurrence",
				second, 1+strings.Count(tc.data[:second], "\n"), first, 1+strings.Count(tc.data[:first], "\n"))
			if err := initConfig(t, tc.data); err == nil || err.Error() != want {
				t.Errorf("init error = %v, want %q", err, want)
			}
		})
	}
	for _, tc := range []struct{ data, want string }{
		{`{"main":"a","reviewer":"a","agents":{"a":{"kind":"codex"},"A":{"kind":"codex"}}}`, "invalid Agent name"},
		{`{"agents":{"a":{"unknown":true}}}`, "unknown field"},
		{valid + ` {}`, "expected exactly one JSON value"},
	} {
		if err := initConfig(t, tc.data); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("init error = %v, want %q", err, tc.want)
		}
	}
	for _, path := range []string{state, filepath.Join(repo, ".git", "bean-project-id")} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatalf("failed init left %s (stat error %v)", path, err)
		}
	}
	if err := initConfig(t, " \n"+valid+"\t\r\n"); err != nil {
		t.Fatal(err)
	}
	st, err := (Store{Dir: state}).read()
	if err != nil || st.Config.Main != "dev" || st.Config.Parallelism != 2 || st.Config.Revisions != 2 {
		t.Fatalf("unexpected initialized config: %+v (%v)", st.Config, err)
	}
}
