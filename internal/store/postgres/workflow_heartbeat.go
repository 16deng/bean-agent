package postgres

import (
	"context"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

func (s *Store) HeartbeatWorkflowExecute(ctx context.Context, ticket, projectID string, request domain.WorkflowStartRequest, admit func(domain.WorkflowClaimScope) bool) (domain.WorkflowHeartbeatReceipt, error) {
	if err := validateWorkflowExecutionRequest(ticket, projectID, request, admit); err != nil {
		return domain.WorkflowHeartbeatReceipt{}, err
	}
	var receipt domain.WorkflowHeartbeatReceipt
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		execution, err := lockWorkflowExecution(ctx, tx, ticket, projectID, request, admit)
		if err != nil {
			return err
		}
		if !execution.running() {
			return domain.WrongState
		}
		receipt.WorkflowStartReceipt = execution.receipt
		return tx.QueryRow(ctx, `UPDATE bean_v2_runs SET last_heartbeat_at=GREATEST(last_heartbeat_at,statement_timestamp())
			WHERE run_id=$1 RETURNING last_heartbeat_at`, request.RunID).Scan(&receipt.LastHeartbeatAt)
	})
	if err != nil {
		return domain.WorkflowHeartbeatReceipt{}, err
	}
	receipt.LastHeartbeatAt = receipt.LastHeartbeatAt.UTC()
	return receipt, nil
}
