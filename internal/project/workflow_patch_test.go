//go:build linux || darwin

package project

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/16deng/bean-agent/internal/domain"
)

func TestWorkflowPatchPathsReportsRenameSourceAndDestination(t *testing.T) {
	root := t.TempDir()
	registrationGit(t, root, "init", "--template=", "-q")
	for _, folder := range []string{"allowed", "temp"} {
		if err := os.Mkdir(filepath.Join(root, folder), 0700); err != nil {
			t.Fatal(err)
		}
	}
	for name, text := range map[string]string{
		"outside.txt":    "unchanged bytes\n",
		"allowed/删除.txt": "remove this file\n",
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	registrationGit(t, root, "add", "--", "outside.txt", "allowed")
	registrationCommit(t, root)
	registrationGit(t, root, "mv", "--", "outside.txt", "allowed/new name.txt")
	registrationGit(t, root, "rm", "--", "allowed/删除.txt")
	patch, err := gitWTRunContext(t.Context(), root, "", nil, "diff", "--cached", "--binary", "-M", "--")
	if err != nil {
		t.Fatal(err)
	}
	index := filepath.Join(root, ".git", "index")
	before, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}
	// Even a scratch parent below a repository must not inherit its Git context.
	t.Setenv("TMPDIR", filepath.Join(root, "temp"))
	paths, err := WorkflowPatchPaths(t.Context(), string(patch))
	if err != nil || !slices.Contains(paths, "outside.txt") || !slices.Contains(paths, "allowed/new name.txt") ||
		!slices.Contains(paths, "allowed/删除.txt") {
		t.Fatalf("Git patch paths %q, error %v", paths, err)
	}
	if err := domain.CheckWorkflowWritePaths([]string{"allowed"}, paths); err != domain.Denied {
		t.Fatalf("rename from outside approved directory: %v", err)
	}
	if err := domain.CheckWorkflowWritePaths([]string{"allowed", "outside.txt"}, paths); err != nil {
		t.Fatalf("both rename endpoints approved: %v", err)
	}
	after, err := os.ReadFile(index)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("patch inspection changed the source index: %v", err)
	}
	if paths, err := WorkflowPatchPaths(t.Context(), "not a Git patch"); err != domain.BadArtifact || paths != nil {
		t.Fatalf("invalid patch inventory: %q (%v)", paths, err)
	}
}
