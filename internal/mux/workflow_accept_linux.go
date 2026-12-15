//go:build linux

package mux

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
)

// The client has validated both digests. Only a current, checked Issue can
// be signed or have its original acceptance receipt retrieved.
func checkWorkflowCandidate(plan domain.WorkflowPlan, d domain.WorkflowDelivery) error {
	issue, ok := workflowDeliveryIssue(plan, d)
	if !ok || plan.Status != "approved" || !d.Current {
		return errors.New("acceptance requires a current delivery of the approved plan")
	}
	pending := d.IssueStatus == "awaiting_accept" && d.AcceptedAt == nil
	replay := d.IssueStatus == "accepted" && d.AcceptedAt != nil
	if !pending && !replay {
		return errors.New("delivery is not awaiting acceptance and has no valid recorded acceptance")
	}
	if (plan.Spec.Reviewer != "" && d.ReviewVerdict == nil) || (d.ReviewVerdict != nil && *d.ReviewVerdict != "approved") {
		return domain.ReviewRequired
	}
	if !slices.EqualFunc(d.Checks, issue.ChecksResolved, func(check domain.WorkflowCheckResult, argv []string) bool {
		return check.Exit == 0 && slices.Equal(check.Argv, argv)
	}) {
		return errors.New("delivery lacks passing results for the approved Issue checks")
	}
	return nil
}

func acceptWorkflowCandidate(ctx context.Context, c client.Client, plan domain.WorkflowPlan, d domain.WorkflowDelivery) (domain.WorkflowAcceptanceReceipt, error) {
	if err := checkWorkflowCandidate(plan, d); err != nil {
		return domain.WorkflowAcceptanceReceipt{}, err
	}
	// AcceptWorkflowDelivery checks project, delivery ID, digest and a nonzero
	// timestamp. Match the rest to the preview, including the original time on replay.
	r, err := c.AcceptWorkflowDelivery(ctx, plan.ProjectID, d.DeliveryID, d.DeliveryDigest)
	if err == nil && r.PlanRevision == plan.Revision && r.PlanDigest == plan.Digest &&
		r.IssueID == d.IssueID && r.RunID == d.RunID && r.Attempt == d.Attempt &&
		(r.AcceptedBy == "owner" || r.AcceptedBy == plan.Spec.Acceptor) &&
		(d.AcceptedAt == nil || r.AcceptedAt.Equal(*d.AcceptedAt)) {
		return r, nil
	}
	switch err {
	case domain.Denied, domain.Fault("unauthenticated"), domain.Invalid, domain.Missing,
		domain.Stale, domain.WrongState, domain.ReviewRequired, domain.BadArtifact:
		return domain.WorkflowAcceptanceReceipt{}, fmt.Errorf("acceptance refused: %w", err)
	}
	// A lost or mismatched response can follow a committed acceptance.
	return domain.WorkflowAcceptanceReceipt{}, errors.New("acceptance unconfirmed. Inspect this delivery without --accept before retrying")
}
