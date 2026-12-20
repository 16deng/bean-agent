package main

import (
	"bytes"
	"os"
	"os/exec"
	"runtime/debug"
	"strings"
	"testing"
)

func TestPrintVersion(t *testing.T) {
	const revision = "0123456789abcdef0123456789abcdef01234567"
	stamped := func(version, modified string) *debug.BuildInfo {
		return &debug.BuildInfo{
			Main: debug.Module{Version: version},
			Settings: []debug.BuildSetting{
				{Key: "vcs.revision", Value: revision},
				{Key: "vcs.modified", Value: modified},
			},
		}
	}
	for _, tt := range []struct {
		name string
		info *debug.BuildInfo
		want string
	}{
		{
			name: "clean checkout",
			info: stamped("v1.2.3", "false"),
			want: "bean module version: v1.2.3\nVCS revision: " + revision + "\nVCS working tree: clean\n",
		},
		{
			name: "modified checkout",
			info: stamped("v1.2.3+dirty", "true"),
			want: "bean module version: v1.2.3+dirty\nVCS revision: " + revision + "\nVCS working tree: dirty\n",
		},
		{
			name: "source archive",
			info: &debug.BuildInfo{Main: debug.Module{Version: "(devel)"}},
			want: "bean module version: (devel)\nVCS revision: unavailable\nVCS working tree: unavailable\n",
		},
		{
			name: "no build information",
			want: "bean module version: unavailable\nVCS revision: unavailable\nVCS working tree: unavailable\n",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var out bytes.Buffer
			if err := printVersion(&out, tt.info); err != nil || out.String() != tt.want {
				t.Fatalf("printVersion = %q, %v; want %q", out.String(), err, tt.want)
			}
		})
	}
}

func TestVersionCommand(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	command := func(args ...string) *exec.Cmd {
		cmd := exec.CommandContext(t.Context(), executable, args...)
		cmd.Dir = home
		cmd.Env = []string{"BEAN_TEST_CLI=1", "HOME=" + home, "BEAN_ADDR=invalid"}
		return cmd
	}
	for _, arg := range []string{"version", "--version"} {
		out, err := command(arg).CombinedOutput()
		if err != nil || !strings.HasPrefix(string(out), "bean module version: ") {
			t.Fatalf("bean %s = %q, %v", arg, out, err)
		}
	}
	var stderr bytes.Buffer
	cmd := command("version", "serve")
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err == nil || len(out) != 0 || stderr.String() != "usage: bean version\n" {
		t.Fatalf("bean version serve: stdout = %q, stderr = %q, err = %v", out, stderr.String(), err)
	}
	entries, err := os.ReadDir(home)
	if err != nil || len(entries) != 0 {
		t.Fatalf("version query changed the empty directory: %v, %v", entries, err)
	}
}
