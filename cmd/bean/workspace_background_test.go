//go:build linux

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestWorkspaceBackgroundPTY(t *testing.T) {
	sandbox := os.Getenv("BEAN_TEST_WORKSPACE_BWRAP")
	if sandbox == "" {
		t.Skip("set BEAN_TEST_WORKSPACE_BWRAP to exercise the project checks in Linux Bubblewrap")
	}
	bin := filepath.Join(t.TempDir(), "bean")
	goExe := os.Getenv("BEAN_GO")
	if goExe == "" {
		goExe = "go"
	}
	if out, err := exec.CommandContext(t.Context(), goExe, "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build bean: %v: %s", err, out)
	}
	out, err := exec.CommandContext(t.Context(), "python3", "../../scripts/test-workspace-background.py", bin, sandbox).CombinedOutput()
	if err != nil {
		t.Fatalf("workspace background PTY: %v: %s", err, out)
	}
	t.Logf("%s", out)
}
