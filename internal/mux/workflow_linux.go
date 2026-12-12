//go:build linux

package mux

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"strings"
	"time"
	"unicode"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/project"
)

func showWorkflow(ctx context.Context, dir string, revision int, deliveryID string, output io.Writer, openClient func() (client.Client, error)) error {
	_, binding, err := project.ReadRepositoryBinding(ctx, dir)
	if err != nil {
		return fmt.Errorf("read project binding: %w", err)
	}
	control, plan, err := openWorkflowPlan(ctx, binding, revision, openClient)
	if err != nil {
		return err
	}
	if deliveryID != "" {
		delivery, err := loadWorkflowDelivery(ctx, control, plan, deliveryID)
		if err != nil {
			return err
		}
		return renderWorkflowDelivery(output, plan, delivery, true)
	}
	if plan.Status != "approved" {
		return fmt.Errorf("the delivery view requires the current approved plan; revision %d is %s", revision, plan.Status)
	}

	var view strings.Builder
	fmt.Fprintf(&view, "Project %s\nApproved plan %d · %s\nBase %s\n", plan.ProjectID, plan.Revision, plan.Digest, plan.Spec.BaseCommit)
	for _, issue := range plan.Spec.Issues {
		fmt.Fprintf(&view, "  %s  ", issue.IssueKey)
		writeDeliveryEvidence(&view, issue.Title, "")
	}
	view.WriteString("Read-only control view\n")
	return writeWorkflowView(output, view.String())
}

func openWorkflowPlan(ctx context.Context, binding domain.ProjectBinding, revision int, openClient func() (client.Client, error)) (client.Client, domain.WorkflowPlan, error) {
	if openClient == nil {
		return client.Client{}, domain.WorkflowPlan{}, errors.New("the control view requires a configured client")
	}
	control, err := openClient()
	if err != nil {
		return client.Client{}, domain.WorkflowPlan{}, err
	}
	addr, err := netip.ParseAddrPort(control.Addr)
	if err != nil || addr.Port() == 0 || addr.Addr().Zone() != "" || !addr.Addr().IsLoopback() {
		return client.Client{}, domain.WorkflowPlan{}, errors.New("the control view requires a numeric loopback address and port")
	}
	// The Git marker selects the project. Credentials can only go to the
	// separately configured control address, which must match the binding.
	if binding.ControlAddr != control.Addr {
		return client.Client{}, domain.WorkflowPlan{}, errors.New("the bound project and configured control addresses differ")
	}
	record, err := control.Project(ctx, binding.ProjectID)
	if err != nil {
		return client.Client{}, domain.WorkflowPlan{}, err
	}
	if record.InitialCommit != binding.InitialCommit {
		return client.Client{}, domain.WorkflowPlan{}, errors.New("control record does not match the Git project binding")
	}
	plan, err := control.WorkflowPlan(ctx, binding.ProjectID, revision)
	if err != nil {
		return client.Client{}, domain.WorkflowPlan{}, err
	}
	return control, plan, nil
}

func loadWorkflowDelivery(ctx context.Context, control client.Client, plan domain.WorkflowPlan, deliveryID string) (domain.WorkflowDelivery, error) {
	if plan.Status == "draft" {
		return domain.WorkflowDelivery{}, errors.New("deliveries require a plan that has been approved")
	}
	delivery, err := control.WorkflowDelivery(ctx, plan.ProjectID, deliveryID)
	if err != nil {
		return domain.WorkflowDelivery{}, err
	}
	if _, ok := workflowDeliveryIssue(plan, delivery); !ok || (delivery.Current && plan.Status != "approved") {
		return domain.WorkflowDelivery{}, errors.New("delivery does not match the selected plan")
	}
	return delivery, nil
}

func workflowDeliveryIssue(plan domain.WorkflowPlan, delivery domain.WorkflowDelivery) (domain.WorkflowIssueSpec, bool) {
	if delivery.ProjectID != plan.ProjectID || delivery.PlanRevision != plan.Revision ||
		delivery.PlanDigest != plan.Digest || delivery.BaseCommit != plan.Spec.BaseCommit {
		return domain.WorkflowIssueSpec{}, false
	}
	for _, issue := range plan.Spec.Issues {
		if issue.IssueKey == delivery.IssueKey {
			return issue, true
		}
	}
	return domain.WorkflowIssueSpec{}, false
}

func renderWorkflowDelivery(output io.Writer, plan domain.WorkflowPlan, delivery domain.WorkflowDelivery, readOnly bool) error {
	state := "archived"
	if delivery.Current {
		state = "current"
	}
	var view strings.Builder
	fmt.Fprintf(&view, "Project %s · plan %d\nPlan SHA-256 %s\nBase %s\nAcceptor %s\n",
		plan.ProjectID, plan.Revision, plan.Digest, plan.Spec.BaseCommit, plan.Spec.Acceptor)
	fmt.Fprintf(&view, "Issue %s (%s) · %s\nRun %s · attempt %d\nDelivery %s · %s\nDelivery SHA-256 %s\nPatch SHA-256 %s\n",
		delivery.IssueKey, delivery.IssueID, delivery.IssueStatus,
		delivery.RunID, delivery.Attempt, delivery.DeliveryID, state, delivery.DeliveryDigest, delivery.PatchSHA)
	if delivery.ReviewVerdict != nil {
		fmt.Fprintf(&view, "Review %s\n", *delivery.ReviewVerdict)
	}
	if delivery.AcceptedAt != nil {
		fmt.Fprintf(&view, "Acceptance recorded at %s\n", delivery.AcceptedAt.UTC().Format(time.RFC3339Nano))
	}
	prefix := ""
	if !readOnly {
		prefix = "| "
		fmt.Fprintf(&view, "Patch size %d bytes\n", len(delivery.PatchText))
		view.WriteString("\nLines marked | escape controls, backslashes and confirmation prompts.\n")
	}
	view.WriteString("\nSummary\n")
	writeDeliveryEvidence(&view, delivery.Summary, prefix)
	view.WriteString("\nPatch\n")
	writeDeliveryEvidence(&view, delivery.PatchText, prefix)
	if len(delivery.Checks) == 0 {
		view.WriteString("\nNo checks recorded\n")
	}
	for _, check := range delivery.Checks {
		fmt.Fprintf(&view, "\nCheck %q · exit %d\n", check.Argv, check.Exit)
		writeDeliveryEvidence(&view, check.Output, prefix)
	}
	if readOnly {
		view.WriteString("\nRead-only control view\n")
	} else {
		fmt.Fprintf(&view, "\nEnd of evidence · issue %s · delivery %s\n", delivery.IssueKey, delivery.DeliveryID)
	}
	return writeWorkflowView(output, view.String())
}

func writeDeliveryEvidence(view *strings.Builder, content, prefix string) {
	for i, r := range content {
		if i == 0 || content[i-1] == '\n' {
			view.WriteString(prefix)
		}
		switch {
		case prefix != "" && r == '\\':
			view.WriteString("\\\\")
		case r != '\n' && (unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == '\u2028' || r == '\u2029'):
			fmt.Fprintf(view, "\\u{%04X}", r)
		default:
			view.WriteRune(r)
		}
	}
	if !strings.HasSuffix(content, "\n") {
		view.WriteByte('\n')
	}
}

func writeWorkflowView(output io.Writer, view string) error {
	// Evidence (including command arguments) must never issue the real prompt
	// or report success. Only the interaction after a complete view may do so.
	view = strings.ReplaceAll(view, "Type ACCEPT", "Type \\u{0041}CCEPT")
	view = strings.ReplaceAll(view, "Acceptance confirmed", "Acceptance \\u{0063}onfirmed")
	n, err := io.WriteString(output, view)
	if err == nil && n != len(view) {
		return io.ErrShortWrite
	}
	return err
}
