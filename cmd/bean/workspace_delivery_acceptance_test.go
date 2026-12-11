//go:build linux || darwin

package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestWorkspaceDeliveryAcceptancePTY(t *testing.T) {
	testWorkspaceDecisionPTY(t, "test-delivery-acceptance.py")
}

func TestWorkspaceIssueDeliveryViewPTY(t *testing.T) {
	testWorkspaceDecisionPTY(t, "test-issue-delivery-view.py")
}

func TestWorkspacePlanApprovalPTY(t *testing.T) {
	testWorkspaceDecisionPTY(t, "test-plan-approval.py")
}

func TestWorkspaceWorkflowPTY(t *testing.T) {
	sandbox := os.Getenv("BEAN_TEST_WORKSPACE_BWRAP")
	if runtime.GOOS != "linux" || sandbox == "" {
		t.Skip("set BEAN_TEST_WORKSPACE_BWRAP to run the terminal workflow with Bubblewrap")
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	fixture := filepath.Join(t.TempDir(), "agent-fixture")
	goExe := os.Getenv("BEAN_GO")
	if goExe == "" {
		goExe = "go"
	}
	if out, err := exec.CommandContext(ctx, goExe, "test", "-c", "-o", fixture, "../../internal/workspace").CombinedOutput(); err != nil {
		t.Fatalf("build workspace fixture: %v: %s", err, out)
	}
	testWorkspaceDecisionPTY(t, "test-workspace-workflow-pty.py", fixture, sandbox)
}

func testWorkspaceDecisionPTY(t *testing.T, script string, args ...string) {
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
	command := append([]string{filepath.Join("../../scripts", script), bin}, args...)
	out, err := exec.CommandContext(ctx, "python3", command...).CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v: %s", script, err, out)
	}
	t.Logf("%s", out)
}
