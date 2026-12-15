package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/project"
)

const workflowSandbox = "/usr/bin/bwrap"

// WorkflowCommand is only valid inside WithWorkflowCommand. Its adapter sees
// an empty, read-only working directory and the selected JSON input on stdin.
type WorkflowCommand struct{ profile Agent }

// WithWorkflowCommand probes isolation before the caller claims any work.
// The operator supplies argv, never a launcher or a command from the project.
func WithWorkflowCommand(ctx context.Context, argv []string, use func(WorkflowCommand) error) error {
	if len(argv) == 0 || !filepath.IsAbs(argv[0]) || use == nil {
		return domain.Invalid
	}
	dir, err := os.MkdirTemp("", "bean-workflow-command-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	if err := os.WriteFile(filepath.Join(dir, ".git"), nil, 0600); err != nil {
		return err
	}
	cfg, empty := Config{Sandbox: workflowSandbox}, &workspaceTree{dir: dir}
	if err := probeCheckSandbox(ctx, cfg, empty); err != nil {
		return err
	}
	cmd, err := sandboxCommand(ctx, cfg, empty, argv)
	if err != nil {
		return err
	}
	// Run the same command adapter with the sandbox as its executable. There is
	// no direct-execution fallback if the launcher or target fails.
	return use(WorkflowCommand{Agent{Kind: "command", Command: cmd.Path, Args: cmd.Args[1:]}})
}

// Execute edits one detached worktree and returns only this issue's delta.
// The control service has already verified the signed dependency closure.
func (c WorkflowCommand) Execute(ctx context.Context, root string, m domain.WorkflowExecuteManifest, upstream []domain.WorkflowUpstreamPatch) (domain.WorkflowDeliveryEvidence, error) {
	var result domain.WorkflowDeliveryEvidence
	if c.profile.Command != workflowSandbox || m.Harness != "command" || m.ValidateScope() != nil {
		return result, domain.Invalid
	}
	if m.KnowledgeManifest != nil && len(m.KnowledgeManifest.Entries) > 0 {
		return result, errors.New("command execution does not support knowledge inputs")
	}
	err := project.WithWorkflowBase(ctx, root, m.BaseCommit, func(repo string) error {
		tree, err := openTree(ctx, repo, repo, m.BaseCommit)
		if err != nil {
			return err
		}
		defer tree.close()
		base, err := tree.materializeWorkflowInputs(ctx, m.BaseCommit, upstream)
		if err != nil {
			return err
		}
		ticket := Ticket{ID: m.IssueKey, Title: m.Title, Brief: m.Title, Agent: m.Role, Write: m.WritePaths}
		files, err := selectedFiles(ctx, tree, base, ticket)
		if err != nil {
			return fmt.Errorf("select approved text files: %w", err)
		}
		answer, err := callAgent(ctx, c.profile, request{Role: "development", Goal: m.Title, Ticket: &ticket, Attempt: m.Attempt, Files: files,
			Instructions: "Implement the approved ticket using only the supplied files. Return JSON {\"changes\":[{\"path\":\"approved file\",\"content\":\"complete new text\"}]}. Use null to delete."})
		if err != nil {
			return err
		}
		result.PatchText, err = tree.workflowDelta(ctx, base, m.WritePaths, answer.Text)
		if err != nil {
			return err
		}
		result.Summary = m.Title
		result.Checks, err = RunWorkflowChecks(ctx, Config{Sandbox: workflowSandbox}, tree.dir, m.ChecksResolved)
		return err
	})
	if err != nil {
		return domain.WorkflowDeliveryEvidence{}, err
	}
	return result, nil
}

func (w *workspaceTree) materializeWorkflowInputs(ctx context.Context, base string, patches []domain.WorkflowUpstreamPatch) (string, error) {
	for _, p := range patches {
		if domain.Hash([]byte(p.PatchText)) != p.PatchSHA {
			return "", domain.BadArtifact
		}
		if p.PatchText != "" {
			if _, err := git(ctx, w.dir, []byte(p.PatchText), "apply", "--cached", "--whitespace=nowarn", "-p1", "-"); err != nil {
				return "", domain.BadArtifact
			}
		}
	}
	if len(patches) > 0 {
		tree, err := git(ctx, w.dir, nil, "write-tree")
		if err != nil {
			return "", err
		}
		base = strings.TrimSpace(string(tree))
	}
	return base, w.materialize(ctx, base)
}

func (w *workspaceTree) workflowDelta(ctx context.Context, base string, paths []string, text string) (string, error) {
	var candidate struct {
		Changes []Change `json:"changes"`
	}
	if structured(text, &candidate) != nil || validateChanges(candidate.Changes, paths) != nil {
		return "", domain.BadArtifact
	}
	if err := w.apply(ctx, candidate.Changes); err != nil {
		return "", err
	}
	patch, err := w.patch(ctx, base, paths)
	if err != nil {
		return "", err
	}
	actual, err := project.WorkflowPatchPaths(ctx, string(patch))
	if err != nil {
		return "", err
	}
	if err := domain.CheckWorkflowWritePaths(paths, actual); err != nil {
		return "", err
	}
	return string(patch), nil
}
