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
		Background struct {
			Rejected     bool `json:"rejected"`
			ShellStarted bool `json:"shell_started"`
			Exit         int  `json:"exit_code"`
		} `json:"background_process_group"`
		PTY struct {
			Real  bool `json:"real_controlling_pty"`
			Input bool `json:"input_observed"`
			Exit  int  `json:"exit_code"`
		} `json:"pty"`
	}
	if err := json.Unmarshal(out, &receipt); err != nil {
		t.Fatalf("incorrect terminal receipt: %s, %v", out, err)
	}
	if !receipt.Reject.Rejected {
		t.Fatalf("non-tty was not rejected: %s", out)
	}
	if !receipt.Background.Rejected || receipt.Background.ShellStarted || receipt.Background.Exit == 0 {
		t.Fatalf("background process group was not rejected before shell startup: %s", out)
	}
	if !receipt.PTY.Real || !receipt.PTY.Input || receipt.PTY.Exit != 23 {
		t.Fatalf("foreground PTY did not preserve interactive shell behavior: %s", out)
	}
	t.Logf("%s", out)
}
