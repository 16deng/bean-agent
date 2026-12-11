package postgres

import (
	"context"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

// HeartbeatWorkflowReview refreshes the assigned and still admitted review.
func (s *Store) HeartbeatWorkflowReview(ctx context.Context, ticket, projectID string, request domain.WorkflowReviewStartRequest, admit func(domain.WorkflowClaimScope) bool) (domain.WorkflowReviewHeartbeatReceipt, error) {
	if err := validateWorkflowReviewAccess(ticket, projectID, admit); err != nil {
		return domain.WorkflowReviewHeartbeatReceipt{}, err
	}
	if err := request.Validate(); err != nil {
		return domain.WorkflowReviewHeartbeatReceipt{}, err
	}
	var receipt domain.WorkflowReviewHeartbeatReceipt
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		review, err := lockAssignedWorkflowReview(ctx, tx, ticket, projectID, request, admit)
		if err != nil {
			return err
		}
		if !review.running() {
			return domain.WrongState
		}
		receipt.WorkflowReviewStartReceipt = review.startReceipt()
		return tx.QueryRow(ctx, `UPDATE bean_v2_runs SET last_heartbeat_at=GREATEST(last_heartbeat_at,statement_timestamp())
			WHERE run_id=$1 RETURNING last_heartbeat_at`, review.receipt.RunID).Scan(&receipt.LastHeartbeatAt)
	})
	if err != nil {
		return domain.WorkflowReviewHeartbeatReceipt{}, err
	}
	receipt.LastHeartbeatAt = receipt.LastHeartbeatAt.UTC()
	return receipt, nil
}
