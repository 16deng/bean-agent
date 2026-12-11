package postgres

import (
	"context"
	"errors"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

// ClaimWorkflowRun assigns a reserved execute attempt to one admitted device lifecycle.
// The trusted policy is evaluated with the ledger and project locks held.
func (s *Store) ClaimWorkflowRun(ctx context.Context, ticket, projectID string, request domain.WorkflowClaimRequest, admit func(domain.WorkflowClaimScope) bool) (domain.WorkflowClaimReceipt, error) {
	if admit == nil {
		return domain.WorkflowClaimReceipt{}, domain.Denied
	}
	if !domain.ValidDigest(ticket) {
		return domain.WorkflowClaimReceipt{}, domain.InvalidDeviceTicket
	}
	if !domain.ValidProjectID(projectID) {
		return domain.WorkflowClaimReceipt{}, domain.Invalid
	}
	if err := request.Validate(); err != nil {
		return domain.WorkflowClaimReceipt{}, err
	}

	receipt := domain.WorkflowClaimReceipt{
		ProjectID: projectID, PlanRevision: request.Revision, PlanDigest: request.Digest,
		RunID: request.RunID, Harness: request.Harness,
	}
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		// Fence revocation and replacement before entering the project transaction.
		if err := lockDeviceLedger(ctx, tx); err != nil {
			return err
		}
		err := tx.QueryRow(ctx, `SELECT device, generation FROM bean_devices
			WHERE hash=$1 AND thread_id=$2 AND revoked_at IS NULL`, domain.Hash([]byte(ticket)), domain.Thread).
			Scan(&receipt.Device, &receipt.Generation)
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.InvalidDeviceTicket
		}
		if err != nil {
			return err
		}
		if !domain.ValidRequestKey(receipt.Device) || !domain.ValidDigest(receipt.Generation) ||
			receipt.Device == ticket || receipt.Generation == ticket {
			return domain.InvalidDeviceTicket
		}
		lifecycle := receipt.Device + ":" + receipt.Generation

		if err := lockWorkflowProject(ctx, tx, projectID); err != nil {
			return err
		}
		err = tx.QueryRow(ctx, `SELECT spec_json->>'base_commit' FROM bean_v2_plans
			WHERE project_id=$1 AND revision=$2 AND digest=$3 AND status='approved'`,
			projectID, request.Revision, request.Digest).Scan(&receipt.BaseCommit)
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.Stale
		}
		if err != nil {
			return err
		}

		var issueStatus, role string
		var workerDevice, harness *string
		err = tx.QueryRow(ctx, `SELECT i.issue_id, i.issue_key, i.status, i.role, i.write_paths,
			r.attempt, r.kind, r.status, r.worker_device, r.harness, r.upstream_deliveries_json
			FROM bean_v2_issues i JOIN bean_v2_runs r USING (issue_id)
			WHERE i.project_id=$1 AND i.plan_revision=$2 AND r.run_id=$3 FOR UPDATE OF i, r`,
			projectID, request.Revision, request.RunID).Scan(&receipt.IssueID, &receipt.IssueKey, &issueStatus, &role, &receipt.WritePaths,
			&receipt.Attempt, &receipt.Kind, &receipt.Status, &workerDevice, &harness, &receipt.UpstreamDeliveries)
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.Missing
		}
		if err != nil {
			return err
		}
		if receipt.Kind != "execute" {
			return domain.WrongState
		}
		if !admit(domain.WorkflowClaimScope{
			ProjectID: projectID, Device: receipt.Device, Generation: receipt.Generation,
			Harness: request.Harness, Role: role, Kind: receipt.Kind,
		}) {
			return domain.Denied
		}
		if issueStatus != "ready" {
			return domain.WrongState
		}
		switch receipt.Status {
		case "claimed":
			if workerDevice == nil || *workerDevice != lifecycle || harness == nil || *harness != request.Harness {
				return domain.WrongState
			}
		case "queued":
			if workerDevice != nil || harness != nil {
				return domain.WrongState
			}
			if err := tx.QueryRow(ctx, `UPDATE bean_v2_runs SET worker_device=$2, harness=$3, status='claimed'
				WHERE run_id=$1 RETURNING status`, request.RunID, lifecycle, request.Harness).Scan(&receipt.Status); err != nil {
				return err
			}
		default:
			return domain.WrongState
		}
		if receipt.WritePaths == nil {
			receipt.WritePaths = []string{}
		}
		if receipt.UpstreamDeliveries == nil {
			receipt.UpstreamDeliveries = []domain.WorkflowUpstreamDelivery{}
		}
		if err := receipt.Validate(projectID, request); err != nil {
			return domain.BadArtifact
		}
		return nil
	})
	if err != nil {
		return domain.WorkflowClaimReceipt{}, err
	}
	return receipt, nil
}
