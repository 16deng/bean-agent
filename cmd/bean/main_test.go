package main

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/16deng/bean-agent/internal/profile"
)

func TestLoginSavesPrivateProfileAndDoctorRuns(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	var out bytes.Buffer
	if err := runLogin([]string{"--server", "http://127.0.0.1:8389", "--token", "synthetic-token", "--prefix-key", "ctrl+x"}, &out); err != nil {
		t.Fatal(err)
	}
	path, err := profile.DefaultPath()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(path, home) {
		t.Fatalf("profile path escaped temp home: %s", path)
	}
	p, err := profile.Load(path)
	if err != nil || p.ServerURL != "http://127.0.0.1:8389" || p.PrefixKey != "ctrl+x" || p.Token != "synthetic-token" {
		t.Fatalf("profile = %+v, err=%v", p, err)
	}
	if st, err := os.Stat(path); err != nil {
		t.Fatal(err)
	} else if runtime.GOOS != "windows" && st.Mode().Perm()&0077 != 0 {
		t.Fatalf("profile permissions too broad: %o", st.Mode().Perm())
	}
	out.Reset()
	if err := runDoctor(nil, &out); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	for _, want := range []string{"claude", "codex", "状态信号源", filepath.Join(home, ".bean", "brain")} {
		if !strings.Contains(text, want) {
			t.Fatalf("doctor output missing %q:/n%s", want, text)
		}
	}
}
