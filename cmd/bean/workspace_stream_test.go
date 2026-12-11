//go:build linux

package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestWorkspaceNativeStreamPTY(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	bin := filepath.Join(t.TempDir(), "bean")
	goExe := os.Getenv("BEAN_GO")
	if goExe == "" {
		goExe = "go"
	}
	if out, err := exec.CommandContext(ctx, goExe, "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build bean: %v: %s", err, out)
	}
	out, err := exec.CommandContext(ctx, "python3", "../../scripts/test-discussion-stream.py", bin).CombinedOutput()
	if err != nil {
		t.Fatalf("discussion stream PTY: %v: %s", err, out)
	}
	t.Logf("%s", out)
}
