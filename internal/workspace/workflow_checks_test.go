package workspace

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"

	"github.com/16deng/bean-agent/internal/domain"
)

func TestRunWorkflowChecksRejectsInvalidInputs(t *testing.T) {
	dir := t.TempDir()
	ctx := t.Context()
	for _, tc := range []struct {
		name     string
		checkout string
		checks   domain.WorkflowChecks
	}{
		{"relative checkout", "work", nil},
		{"missing checkout", filepath.Join(dir, "missing"), nil},
		{"empty command", dir, domain.WorkflowChecks{{}}},
		{"invalid argument", dir, domain.WorkflowChecks{{"true", "a\x00b"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, err := RunWorkflowChecks(ctx, Config{}, tc.checkout, tc.checks); err != domain.Invalid || got != nil {
				t.Fatalf("invalid input returned %+v (%v)", got, err)
			}
		})
	}
	if got, err := RunWorkflowChecks(ctx, Config{Sandbox: "/usr/bin/false"}, dir, nil); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("empty frozen suite: %+v (%v)", got, err)
	}
	checks := domain.WorkflowChecks{{"/bin/true"}}
	if got, err := RunWorkflowChecks(ctx, Config{Sandbox: "/usr/bin/false"}, dir, checks); err == nil || got != nil {
		t.Fatalf("unavailable sandbox: %+v (%v)", got, err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if got, err := RunWorkflowChecks(canceled, Config{}, dir, checks); !errors.Is(err, context.Canceled) || got != nil {
		t.Fatalf("cancelled check: %+v (%v)", got, err)
	}
}

func TestRunWorkflowChecksUsesIsolatedTree(t *testing.T) {
	launcher := os.Getenv("BEAN_TEST_WORKSPACE_BWRAP")
	if runtime.GOOS != "linux" || launcher == "" {
		t.Skip("requires the configured Linux Bubblewrap fixture")
	}
	dir := t.TempDir()
	hidden := filepath.Join(t.TempDir(), "private.txt")
	readme := filepath.Join(dir, "README.md")
	for name, contents := range map[string]string{readme: "approved working tree\n", hidden: "synthetic out-of-scope file", filepath.Join(dir, ".git"): "trusted metadata"} {
		if err := os.WriteFile(name, []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("BEAN_TEST_CHECK_CANARY", "synthetic ambient value")
	checks := domain.WorkflowChecks{
		{"/bin/sh", "-c", `test -c .git && test -z "$BEAN_TEST_CHECK_CANARY" && test ! -e "$1" && cat README.md`, "fixture", hidden},
		{"/bin/sh", "-c", `if touch unexpected 2>/dev/null; then exit 88; fi; printf 'blocked\000\377'; exit 7`},
		{"/bin/sh", "-c", `test ! -e unexpected && printf 'last'`},
	}
	receipt, err := RunWorkflowChecks(t.Context(), Config{Sandbox: launcher}, dir, checks)
	want := []domain.WorkflowCheckResult{
		{Argv: checks[0], Exit: 0, Output: "approved working tree\n"},
		{Argv: checks[1], Exit: 7, Output: "blocked\\x00\uFFFD"},
		{Argv: checks[2], Exit: 0, Output: "last"},
	}
	if err != nil || !reflect.DeepEqual(receipt, want) {
		t.Fatalf("ordered check evidence: got %+v (%v), want %+v", receipt, err, want)
	}
	if _, err := os.Stat(filepath.Join(dir, "unexpected")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("sandbox modified the supplied checkout: %v", err)
	}
	if actual, err := os.ReadFile(filepath.Join(dir, ".git")); err != nil || string(actual) != "trusted metadata" {
		t.Fatalf("Git administrative file changed: %q (%v)", actual, err)
	}
}
