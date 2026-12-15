package postgres

import (
	"context"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

// StartWorkflowReview starts the assigned review once and records its first
// heartbeat. The issue stays in review while the worker produces a decision.
func (s *Store) StartWorkflowReview(ctx context.Context, ticket, projectID string, request domain.WorkflowReviewStartRequest, admit func(domain.WorkflowClaimScope) bool) (domain.WorkflowReviewStartReceipt, error) {
	if err := validateWorkflowReviewAccess(ticket, projectID, admit); err != nil {
		return domain.WorkflowReviewStartReceipt{}, err
	}
	if err := request.Validate(); err != nil {
		return domain.WorkflowReviewStartReceipt{}, err
	}
	var receipt domain.WorkflowReviewStartReceipt
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		review, err := lockAssignedWorkflowReview(ctx, tx, ticket, projectID, request, admit)
		if err != nil {
			return err
		}
		switch {
		case review.running():
			// An exact replay preserves the heartbeat already on the Run.
		case review.runStatus == "claimed" && !review.hasHeartbeat:
			updated, err := tx.Exec(ctx, `UPDATE bean_v2_runs SET status='running',last_heartbeat_at=statement_timestamp()
				WHERE run_id=$1`, review.receipt.RunID)
			if err != nil {
				return err
			}
			if updated.RowsAffected() != 1 {
				return domain.BadArtifact
			}
		default:
			return domain.WrongState
		}
		receipt = review.startReceipt()
		return nil
	})
	if err != nil {
		return domain.WorkflowReviewStartReceipt{}, err
	}
	return receipt, nil
}

// Start and heartbeat use the same live authority checks for the assignment.
func lockAssignedWorkflowReview(ctx context.Context, tx pgx.Tx, ticket, projectID string, request domain.WorkflowReviewStartRequest, admit func(domain.WorkflowClaimScope) bool) (lockedWorkflowReview, error) {
	review, err := lockWorkflowReview(ctx, tx, ticket, projectID, request.Claim, request.BaseCommit, admit)
	if err != nil {
		return lockedWorkflowReview{}, err
	}
	if !review.assignedToCaller() {
		return lockedWorkflowReview{}, domain.Denied
	}
	return review, nil
}

func (r lockedWorkflowReview) running() bool {
	return r.runStatus == "running" && r.hasHeartbeat
}

func (r lockedWorkflowReview) startReceipt() domain.WorkflowReviewStartReceipt {
	claim := r.receipt
	return domain.WorkflowReviewStartReceipt{
		WorkflowStartReceipt: domain.WorkflowStartReceipt{
			ProjectID: claim.ProjectID, PlanRevision: claim.PlanRevision, PlanDigest: claim.PlanDigest, IssueID: claim.IssueID,
			RunID: claim.RunID, Attempt: claim.Attempt, Harness: claim.Harness, BaseCommit: claim.BaseCommit, Status: "running",
		},
		TargetDeliveryID: claim.TargetDeliveryID, TargetDeliveryDigest: claim.TargetDeliveryDigest,
		TargetRunID: claim.TargetRunID, TargetAttempt: claim.TargetAttempt,
		WritePaths: claim.WritePaths, UpstreamDeliveries: claim.UpstreamDeliveries,
	}
}
