package postgres

import (
	"context"
	"errors"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

func (s *Store) DelegateWorkflowRun(ctx context.Context, actor, projectID string, request domain.WorkflowRunRequest) (domain.WorkflowRunReceipt, error) {
	if actor != "owner" && actor != "main" {
		return domain.WorkflowRunReceipt{}, domain.Denied
	}
	if !domain.ValidProjectID(projectID) {
		return domain.WorkflowRunReceipt{}, domain.Invalid
	}
	if err := request.Validate(); err != nil {
		return domain.WorkflowRunReceipt{}, err
	}
	requestDigest := request.PayloadDigest(projectID)
	receipt := domain.WorkflowRunReceipt{ProjectID: projectID, PlanRevision: request.Revision, IssueKey: request.IssueKey}
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		// Hold the Main handoff lock through commit, taking it before the project lock.
		if actor == "main" {
			if err := lockThread(ctx, tx); err != nil {
				return err
			}
		}
		// Approval and dispatch share the project lock, including when replaying a receipt.
		if err := lockWorkflowProject(ctx, tx, projectID); err != nil {
			return err
		}
		var acceptor, planStatus string
		err := tx.QueryRow(ctx, `SELECT digest, spec_json->>'acceptor', status FROM bean_v2_plans WHERE project_id=$1 AND revision=$2`,
			projectID, request.Revision).Scan(&receipt.PlanDigest, &acceptor, &planStatus)
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.Stale
		}
		if err != nil {
			return err
		}
		if planStatus == "draft" {
			return domain.Stale
		}
		var status string
		var dependencies []string
		err = tx.QueryRow(ctx, `SELECT issue_id, status, depends_on FROM bean_v2_issues
			WHERE project_id=$1 AND plan_revision=$2 AND issue_key=$3 FOR UPDATE`,
			projectID, request.Revision, request.IssueKey).Scan(&receipt.IssueID, &status, &dependencies)
		if errors.Is(err, pgx.ErrNoRows) {
			if planStatus != "approved" || receipt.PlanDigest != request.Digest {
				return domain.Stale
			}
			return domain.Missing
		}
		if err != nil {
			return err
		}

		// Prefer the asked-for key over other attempts so later activity cannot change a replay.
		err = tx.QueryRow(ctx, `SELECT run_id, attempt, kind, idempotency_key, request_payload_sha256, upstream_deliveries_json, created_at
			FROM bean_v2_runs WHERE issue_id=$1 ORDER BY (idempotency_key=$2) DESC, attempt LIMIT 1`,
			receipt.IssueID, request.IdempotencyKey).Scan(&receipt.RunID, &receipt.Attempt, &receipt.Kind,
			&receipt.IdempotencyKey, &receipt.RequestPayloadSHA256, &receipt.UpstreamDeliveries, &receipt.CreatedAt)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if err == nil && receipt.IdempotencyKey == request.IdempotencyKey {
			if receipt.PlanDigest != request.Digest || receipt.RequestPayloadSHA256 != requestDigest || receipt.Kind != "execute" || receipt.Attempt != 1 {
				return domain.KeyConflict
			}
			return nil
		}
		// An archived receipt grants no execution authority. Only a current plan can queue a new Run.
		if planStatus != "approved" || receipt.PlanDigest != request.Digest {
			return domain.Stale
		}
		if err == nil || status != "ready" {
			return domain.WrongState
		}
		pins, err := acceptedWorkflowDependencies(ctx, tx, projectID, request.Revision, dependencies, acceptor)
		if err != nil {
			return err
		}
		receipt.RunID = "run_" + domain.Hash([]byte(receipt.IssueID+":execute:1"))
		receipt.Attempt = 1
		receipt.Kind = "execute"
		receipt.IdempotencyKey = request.IdempotencyKey
		receipt.RequestPayloadSHA256 = requestDigest
		receipt.UpstreamDeliveries = pins
		return tx.QueryRow(ctx, `INSERT INTO bean_v2_runs
			(run_id, issue_id, attempt, kind, idempotency_key, request_payload_sha256, upstream_deliveries_json, status, created_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, 'queued', statement_timestamp()) RETURNING created_at`,
			receipt.RunID, receipt.IssueID, receipt.Attempt, receipt.Kind, receipt.IdempotencyKey,
			receipt.RequestPayloadSHA256, receipt.UpstreamDeliveries).Scan(&receipt.CreatedAt)
	})
	if err != nil {
		return domain.WorkflowRunReceipt{}, err
	}
	receipt.CreatedAt = receipt.CreatedAt.UTC()
	return receipt, nil
}

func acceptedWorkflowDependencies(ctx context.Context, tx pgx.Tx, projectID string, revision int, dependencies []string, acceptor string) ([]domain.WorkflowUpstreamDelivery, error) {
	pins := make([]domain.WorkflowUpstreamDelivery, 0, len(dependencies))
	if len(dependencies) == 0 {
		return pins, nil
	}
	rows, err := tx.Query(ctx, `SELECT upstream.issue_key, delivery.delivery_id, delivery.delivery_digest
		FROM unnest($3::text[]) WITH ORDINALITY AS dependency(issue_key, position)
		JOIN bean_v2_issues upstream ON upstream.project_id=$1 AND upstream.plan_revision=$2 AND upstream.issue_key=dependency.issue_key
		JOIN bean_v2_deliveries delivery ON delivery.issue_id=upstream.issue_id AND delivery.delivery_id=upstream.current_delivery_id
		WHERE upstream.status='accepted' AND delivery.accepted_at IS NOT NULL
			AND (delivery.accepted_by='owner' OR ($4='main' AND delivery.accepted_by='main'))
		ORDER BY dependency.position FOR SHARE OF upstream, delivery`, projectID, revision, dependencies, acceptor)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var pin domain.WorkflowUpstreamDelivery
		if err = rows.Scan(&pin.IssueKey, &pin.DeliveryID, &pin.Digest); err != nil {
			return nil, err
		}
		if !domain.ValidRequestKey(pin.DeliveryID) {
			return nil, domain.BadArtifact
		}
		pins = append(pins, pin)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	if len(pins) != len(dependencies) {
		return nil, domain.WrongState
	}
	return pins, nil
}
