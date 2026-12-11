//go:build linux

package mux

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/project"
)

func showWorkflow(ctx context.Context, dir string, revision int, deliveryID string, output io.Writer, openClient func() (client.Client, error)) error {
	binding, err := project.ReadRepositoryBinding(ctx, dir)
	if err != nil {
		return fmt.Errorf("read project binding: %w", err)
	}
	if openClient == nil {
		return errors.New("the control view requires a configured client")
	}
	control, err := openClient()
	if err != nil {
		return err
	}
	addr, err := netip.ParseAddrPort(control.Addr)
	if err != nil || addr.Port() == 0 || addr.Addr().Zone() != "" || !addr.Addr().IsLoopback() {
		return errors.New("the control view requires a numeric loopback address and port")
	}
	// The Git marker selects the project. Credentials can only go to the
	// separately configured control address, which must match the binding.
	if binding.ControlAddr != control.Addr {
		return errors.New("the bound project and configured control addresses differ")
	}
	plan, err := control.WorkflowPlan(ctx, binding.ProjectID, revision)
	if err != nil {
		return err
	}
	if deliveryID != "" {
		return showWorkflowDelivery(ctx, output, control, plan, deliveryID)
	}
	if plan.Status != "approved" {
		return fmt.Errorf("the delivery view requires the current approved plan; revision %d is %s", revision, plan.Status)
	}

	var view strings.Builder
	fmt.Fprintf(&view, "Project %s\nApproved plan %d · %s\nBase %s\n", plan.ProjectID, plan.Revision, plan.Digest, plan.Spec.BaseCommit)
	for _, issue := range plan.Spec.Issues {
		fmt.Fprintf(&view, "  %s  %s\n", issue.IssueKey, issue.Title)
	}
	view.WriteString("Read-only control view\n")
	_, err = io.WriteString(output, view.String())
	return err
}

func showWorkflowDelivery(ctx context.Context, output io.Writer, control client.Client, plan domain.WorkflowPlan, deliveryID string) error {
	if plan.Status == "draft" {
		return errors.New("deliveries require a plan that has been approved")
	}
	delivery, err := control.WorkflowDelivery(ctx, plan.ProjectID, deliveryID)
	if err != nil {
		return err
	}
	hasIssue := slices.ContainsFunc(plan.Spec.Issues, func(issue domain.WorkflowIssueSpec) bool {
		return issue.IssueKey == delivery.IssueKey
	})
	if delivery.PlanRevision != plan.Revision || delivery.PlanDigest != plan.Digest || delivery.BaseCommit != plan.Spec.BaseCommit ||
		(delivery.Current && plan.Status != "approved") || !hasIssue {
		return errors.New("delivery does not match the selected plan")
	}

	state := "archived"
	if delivery.Current {
		state = "current"
	}
	var view strings.Builder
	fmt.Fprintf(&view, "Project %s · plan %d\nIssue %s (%s) · %s\nRun %s · attempt %d\nDelivery %s · %s\nDelivery SHA-256 %s\nPatch SHA-256 %s\n",
		delivery.ProjectID, delivery.PlanRevision, delivery.IssueKey, delivery.IssueID, delivery.IssueStatus,
		delivery.RunID, delivery.Attempt, delivery.DeliveryID, state, delivery.DeliveryDigest, delivery.PatchSHA)
	if delivery.ReviewVerdict != nil {
		fmt.Fprintf(&view, "Review %s\n", *delivery.ReviewVerdict)
	}
	if delivery.AcceptedAt != nil {
		fmt.Fprintf(&view, "Acceptance recorded at %s\n", delivery.AcceptedAt.UTC().Format(time.RFC3339))
	}
	view.WriteString("\nSummary\n")
	writeDeliveryEvidence(&view, delivery.Summary)
	view.WriteString("\nPatch\n")
	writeDeliveryEvidence(&view, delivery.PatchText)
	for _, check := range delivery.Checks {
		fmt.Fprintf(&view, "\nCheck %q · exit %d\n", check.Argv, check.Exit)
		writeDeliveryEvidence(&view, check.Output)
	}
	view.WriteString("\nRead-only control view\n")
	_, err = io.WriteString(output, view.String())
	return err
}

func writeDeliveryEvidence(view *strings.Builder, content string) {
	for _, r := range content {
		if r != '\n' && r != '\t' && (unicode.IsControl(r) || unicode.Is(unicode.Cf, r)) {
			fmt.Fprintf(view, "\\u{%04X}", r)
		} else {
			view.WriteRune(r)
		}
	}
	if !strings.HasSuffix(content, "\n") {
		view.WriteByte('\n')
	}
}
