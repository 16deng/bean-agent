//go:build linux || darwin

package workspace

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/project"
)

func TestWorkflowCommandPrivateDelta(t *testing.T) {
	ctx, src := t.Context(), t.TempDir()
	run := func(args ...string) []byte {
		t.Helper()
		out, err := git(ctx, src, nil, args...)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	run("init", "-q")
	put := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(src, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	put("input.txt", "first\n")
	put("task file.txt", "old\n")
	run("add", "--all")
	run("-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "frozen source")
	base := strings.TrimSpace(string(run("rev-parse", "HEAD")))
	var patches []domain.WorkflowUpstreamPatch
	for _, content := range []string{"second\n", "third\n"} {
		put("input.txt", content)
		diff := run("diff", "--", "input.txt")
		patches = append(patches, domain.WorkflowUpstreamPatch{PatchSHA: domain.Hash(diff), PatchText: string(diff)})
		run("add", "input.txt")
	}
	put("task file.txt", "uncommitted user edit\n")
	before := run("status", "--porcelain")
	worktrees := run("worktree", "list", "--porcelain")
	objects := run("count-objects", "-v")
	var private string
	err := project.WithWorkflowBase(ctx, src, base, func(repo string) error {
		private = repo
		tree, err := openTree(ctx, repo, repo, base)
		if err != nil {
			return err
		}
		defer tree.close()
		altered := patches[0]
		altered.PatchText += " "
		if _, err := tree.materializeWorkflowInputs(ctx, base, []domain.WorkflowUpstreamPatch{altered}); err != domain.BadArtifact {
			t.Fatalf("upstream digest: %v", err)
		}
		start, err := tree.materializeWorkflowInputs(ctx, base, patches)
		if err != nil {
			return err
		}
		if b, err := tree.readText("input.txt"); err != nil || string(b) != "third\n" {
			t.Fatalf("dependency order: %q %v", b, err)
		}
		scope := []string{"task file.txt"}
		files, err := selectedFiles(ctx, tree, start, Ticket{Write: scope})
		if err != nil || len(files) != 1 || files[scope[0]] != "old\n" {
			t.Fatalf("selection: %v %v", files, err)
		}
		for _, invalid := range []string{
			`{"changes":[{"path":"input.txt","content":"other"}]}`,
			`{"changes":[{"path":"task file.txt","rename_from":"input.txt"}]}`,
			`{"changes":[{"path":"task file.txt"}]}`,
		} {
			if _, err := tree.workflowDelta(ctx, start, scope, invalid); err != domain.BadArtifact {
				t.Fatalf("invalid edit: %v", err)
			}
		}
		patch, err := tree.workflowDelta(ctx, start, scope, `{"changes":[{"path":"task file.txt","content":"done\n"}]}`)
		if err != nil {
			return err
		}
		if strings.Contains(patch, "input.txt") || !strings.Contains(patch, "-old\n+done\n") {
			t.Fatalf("wrong delta: %q", patch)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(private); !os.IsNotExist(err) {
		t.Fatalf("private repository retained: %v", err)
	}
	if !bytes.Equal(before, run("status", "--porcelain")) || !bytes.Equal(worktrees, run("worktree", "list", "--porcelain")) ||
		!bytes.Equal(objects, run("count-objects", "-v")) {
		t.Fatal("source Git state changed")
	}
	if raw, err := os.ReadFile(filepath.Join(src, "task file.txt")); err != nil || string(raw) != "uncommitted user edit\n" {
		t.Fatal("source file changed")
	}
}
