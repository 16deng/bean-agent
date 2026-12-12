//go:build linux

package mux

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/16deng/bean-agent/internal/client"
)

// The prompt and the POST use the same snapshot. In particular, never look up
// a replacement delivery or switch projects after the operator has read it.
func runWorkflowAcceptance(ctx context.Context, dir string, revision int, deliveryID string, input *os.File, output io.Writer, openClient func() (client.Client, error)) error {
	if err := requireWorkflowTerminal(input, output); err != nil {
		return err
	}
	repo, err := workflowBranchRepository(ctx, dir)
	if err != nil {
		return fmt.Errorf("read project binding: %w", err)
	}
	stillBound := func() error {
		current, err := workflowBranchRepository(ctx, dir)
		if err != nil || current.binding != repo.binding || !os.SameFile(repo.worktree, current.worktree) ||
			!os.SameFile(repo.gitDir, current.gitDir) {
			return errors.New("project binding changed or became unavailable")
		}
		return nil
	}
	control, plan, err := openWorkflowPlan(ctx, repo.binding, revision, openClient)
	if err != nil {
		return err
	}
	delivery, err := loadWorkflowDelivery(ctx, control, plan, deliveryID)
	if err != nil {
		return err
	}
	if err := checkWorkflowCandidate(plan, delivery); err != nil {
		return err
	}
	save, err := prepareWorkflowBranch(ctx, repo, plan, delivery)
	if err != nil {
		return fmt.Errorf("cannot prepare delivery at the approved Git base: %w", err)
	}
	if err := renderWorkflowDelivery(output, plan, delivery, false); err != nil {
		return err
	}
	if err := confirmWorkflowAcceptance(input, output); err != nil {
		return err
	}
	if err := stillBound(); err != nil {
		return err
	}
	receipt, err := acceptWorkflowCandidate(ctx, control, plan, delivery)
	if err != nil {
		return err
	}

	// The server transaction is committed. A later local failure cannot undo
	// it, and must not be described as a failed acceptance.
	confirmed := fmt.Sprintf("Acceptance confirmed: %s · %s · %s · %s",
		receipt.DeliveryID, receipt.DeliveryDigest, receipt.AcceptedBy, receipt.AcceptedAt.UTC().Format(time.RFC3339Nano))
	var local DeliveryReceipt
	if err = stillBound(); err == nil {
		local, err = save(receipt)
	}
	if err != nil {
		return fmt.Errorf("%s\nLocal save unconfirmed. Check the repository, then reopen this exact delivery with --accept: %w", confirmed, err)
	}
	if local.Mode == DeliveryNoChanges {
		_, err = fmt.Fprintln(output, confirmed+"\nNo patch changes. No branch created.")
	} else {
		_, err = fmt.Fprintf(output, "%s\nGit branch: %s\n", confirmed, local.Branch)
	}
	return err
}
