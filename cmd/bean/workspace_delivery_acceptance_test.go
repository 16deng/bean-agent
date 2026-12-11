//go:build linux || darwin

package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestWorkspaceDeliveryAcceptancePTY(t *testing.T) {
	testWorkspaceDecisionPTY(t, "test-delivery-acceptance.py")
}

func TestWorkspacePlanApprovalPTY(t *testing.T) {
	testWorkspaceDecisionPTY(t, "test-plan-approval.py")
}

func testWorkspaceDecisionPTY(t *testing.T, script string) {
	t.Helper()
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
	out, err := exec.CommandContext(ctx, "python3", filepath.Join("../../scripts", script), bin).CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v: %s", script, err, out)
	}
	t.Logf("%s", out)
}
