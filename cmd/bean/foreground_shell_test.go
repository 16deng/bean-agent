//go:build linux || darwin

package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestForegroundShellPTY(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "bean")
	goExe := os.Getenv("BEAN_GO")
	if goExe == "" {
		goExe = "go"
	}
	if out, e := exec.CommandContext(t.Context(), goExe, "build", "-o", bin, ".").CombinedOutput(); e != nil {
		t.Fatalf("build: %v: %s", e, out)
	}
	out, e := exec.CommandContext(t.Context(), "python3", "../../scripts/test-foreground-pty.py", "--bean", bin).CombinedOutput()
	if e != nil {
		t.Fatalf("actual PTY: %v: %s", e, out)
	}
	var receipt struct {
		Reject struct {
			Rejected bool `json:"rejected"`
		} `json:"non_tty"`
		PTY struct {
			Real  bool `json:"real_controlling_pty"`
			Input bool `json:"input_observed"`
			Exit  int  `json:"exit_code"`
		} `json:"pty"`
	}
	if err := json.Unmarshal(out, &receipt); err != nil || !receipt.Reject.Rejected || !receipt.PTY.Real || !receipt.PTY.Input || receipt.PTY.Exit != 23 {
		t.Fatalf("incorrect terminal receipt: %s, %v", out, err)
	}
	t.Logf("%s", out)
}
