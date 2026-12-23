package postgres

import (
	"context"
	"fmt"
	"time"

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
		if err := tx.QueryRow(ctx, `UPDATE bean_v2_runs SET last_heartbeat_at=GREATEST(last_heartbeat_at,statement_timestamp())
			WHERE run_id=$1 RETURNING last_heartbeat_at`, request.RunID).Scan(&receipt.LastHeartbeatAt); err != nil {
			return err
		}
		if status := request.AgentStatus(); status != nil {
			if _, err := tx.Exec(ctx, `INSERT INTO bean_v2_run_status
				(run_id, attempt, agent_state, state_source, summary, attach_session, pty_rows, pty_cols, updated_at)
				VALUES ($1,$2,$3,$4,$5,$6,$7,$8,statement_timestamp())
				ON CONFLICT (run_id) DO UPDATE SET
					attempt=EXCLUDED.attempt, agent_state=EXCLUDED.agent_state, state_source=EXCLUDED.state_source,
					summary=EXCLUDED.summary, attach_session=EXCLUDED.attach_session,
					pty_rows=EXCLUDED.pty_rows, pty_cols=EXCLUDED.pty_cols, updated_at=statement_timestamp()`,
				request.RunID, request.Attempt, status.AgentState, status.StateSource, status.Summary,
				status.AttachSession, status.Rows, status.Cols); err != nil {
				return err
			}
			if status.AgentState == "blocked" {
				if _, _, err := createInboxItemTx(ctx, tx, projectID, domain.InboxCreateRequest{
					IssueID: execution.receipt.IssueID, Kind: domain.InboxKindAgentBlocked,
					DedupeKey: fmt.Sprintf("blocked:%s:%d", request.RunID, request.Attempt),
					Title:     "Agent blocked: " + execution.issue.IssueKey, Summary: status.Summary,
				}, time.Now().UTC()); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return domain.WorkflowHeartbeatReceipt{}, err
	}
	receipt.LastHeartbeatAt = receipt.LastHeartbeatAt.UTC()
	return receipt, nil
}
