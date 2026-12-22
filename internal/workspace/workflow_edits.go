package workspace

import (
	"bytes"
	"context"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/project"
)

// RunWorkflowEdits prepares an isolated private checkout at the manifest's
// frozen base plus approved upstream patches, runs edit directly against that
// checkout's working tree (for a Headless PTY native CLI), then rejects any
// out-of-scope path and returns bounded delivery evidence plus check results.
// The business repository is never written; all objects live in a temp repo.
func RunWorkflowEdits(ctx context.Context, root string, m domain.WorkflowExecuteManifest, upstream []domain.WorkflowUpstreamPatch, edit func(ctx context.Context, checkout string) error) (domain.WorkflowDeliveryEvidence, error) {
	var result domain.WorkflowDeliveryEvidence
	if edit == nil || m.ValidateScope() != nil || !domain.ValidGitCommit(m.BaseCommit) {
		return result, domain.Invalid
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
		if err := edit(ctx, tree.dir); err != nil {
			return err
		}
		patch, err := tree.captureWorkingDelta(ctx, base, m.WritePaths)
		if err != nil {
			return err
		}
		result.PatchText = string(patch)
		result.Summary = m.Title
		result.Checks, err = RunWorkflowChecks(ctx, Config{Sandbox: workflowSandbox}, tree.dir, m.ChecksResolved)
		return err
	})
	if err != nil {
		return domain.WorkflowDeliveryEvidence{}, err
	}
	return result, nil
}

// captureWorkingDelta stages edits in the private checkout, verifies every
// changed path is authorized by writePaths (including newly created files),
// and returns the canonical binary patch against base.
func (w *workspaceTree) captureWorkingDelta(ctx context.Context, base string, writePaths []string) ([]byte, error) {
	if _, err := git(ctx, w.dir, nil, "add", "-A", "--", "."); err != nil {
		return nil, err
	}
	namesRaw, err := git(ctx, w.dir, nil, "diff", "--cached", "--name-only", "-z", base, "--")
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, raw := range bytes.Split(namesRaw, []byte{0}) {
		if len(raw) > 0 {
			paths = append(paths, string(raw))
		}
	}
	if len(paths) == 0 {
		return nil, nil
	}
	if err := domain.CheckWorkflowWritePaths(writePaths, paths); err != nil {
		return nil, err
	}
	patch, err := git(ctx, w.dir, nil, "diff", "--cached", "--binary", "--no-ext-diff", "--no-textconv",
		"--no-renames", base, "--")
	if err != nil {
		return nil, err
	}
	actual, err := project.WorkflowPatchPaths(ctx, string(patch))
	if err != nil {
		return nil, err
	}
	if err := domain.CheckWorkflowWritePaths(writePaths, actual); err != nil {
		return nil, err
	}
	return patch, nil
}
