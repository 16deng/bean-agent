package profile

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestSaveUsesPrivatePermissions(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".bean", "profile.json")
	p := Profile{ServerURL: "http://127.0.0.1:8389", Token: "secret-token", PrefixKey: "ctrl+x"}
	if err := Save(path, p); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
		t.Fatalf("profile mode = %o, want 0600", info.Mode().Perm())
	}
	dirInfo, err := os.Stat(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && dirInfo.Mode().Perm() != 0700 {
		t.Fatalf("profile dir mode = %o, want 0700", dirInfo.Mode().Perm())
	}
	again, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if again.ServerURL != p.ServerURL || again.Token != p.Token || again.PrefixKey != p.PrefixKey || again.SchemaVersion != 1 {
		t.Fatalf("loaded profile = %+v", again)
	}
}

func TestLoadMissingAndEmptyFileDefaults(t *testing.T) {
	dir := t.TempDir()
	missing, err := Load(filepath.Join(dir, "missing.json"))
	if err != nil || missing.SchemaVersion != 1 {
		t.Fatalf("missing profile = %+v, err=%v", missing, err)
	}
	empty := filepath.Join(dir, "empty.json")
	if err := os.WriteFile(empty, nil, 0600); err != nil {
		t.Fatal(err)
	}
	got, err := Load(empty)
	if err != nil || got.SchemaVersion != 1 {
		t.Fatalf("empty profile = %+v, err=%v", got, err)
	}
	blank := filepath.Join(dir, "blank.json")
	if err := os.WriteFile(blank, []byte(" \n\t"), 0600); err != nil {
		t.Fatal(err)
	}
	got, err = Load(blank)
	if err != nil || got.SchemaVersion != 1 {
		t.Fatalf("blank profile = %+v, err=%v", got, err)
	}
}

func TestResolvePrefixKeyTmuxAvoidance(t *testing.T) {
	cases := []struct {
		name   string
		prefix string
		tmux   bool
		wantB  byte
		wantS  string
	}{
		{"default outside tmux", "", false, 0x02, "ctrl+b"},
		{"default inside tmux", "", true, 0x01, "ctrl+a"},
		{"explicit ctrl+x outside tmux", "ctrl+x", false, 0x18, "ctrl+x"},
		{"explicit ctrl+x inside tmux", "ctrl+x", true, 0x18, "ctrl+x"},
		{"explicit ctrl+b inside tmux wins", "ctrl+b", true, 0x02, "ctrl+b"},
		{"invalid falls back to tmux default", "ctrl+1", true, 0x01, "ctrl+a"},
		{"invalid falls back to standard default", "nope", false, 0x02, "ctrl+b"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b, s := ResolvePrefixKey(Profile{PrefixKey: tc.prefix}, tc.tmux)
			if b != tc.wantB || s != tc.wantS {
				t.Fatalf("ResolvePrefixKey(%q, %v) = (%#x, %q), want (%#x, %q)", tc.prefix, tc.tmux, b, s, tc.wantB, tc.wantS)
			}
		})
	}
}

func TestBrainDirFallbackAndVault(t *testing.T) {
	got, err := Default().BrainDir()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(filepath.ToSlash(got), "/.bean/brain") {
		t.Fatalf("default brain dir = %q", got)
	}
	vault := t.TempDir()
	got, err = (Profile{QBase: QBaseConfig{VaultDir: vault}}).BrainDir()
	if err != nil || got != filepath.Clean(vault) {
		t.Fatalf("vault brain dir = %q, err=%v", got, err)
	}
}

func TestDoctorRendersTable(t *testing.T) {
	report, err := Doctor(Default(), "test-profile.json")
	if err != nil {
		t.Fatal(err)
	}
	out := RenderDoctor(report)
	for _, want := range []string{"claude", "codex", "状态信号源", "中央记忆目录", "hook+pty"} {
		if !strings.Contains(out, want) {
			t.Fatalf("doctor output missing %q:\n%s", want, out)
		}
	}
}
