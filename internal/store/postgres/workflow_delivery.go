package postgres

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

func (s *Store) WorkflowDelivery(ctx context.Context, actor, projectID, deliveryID string) (domain.WorkflowDelivery, error) {
	if actor != "owner" && actor != "main" {
		return domain.WorkflowDelivery{}, domain.Denied
	}
	if !domain.ValidProjectID(projectID) || !domain.ValidRequestKey(deliveryID) {
		return domain.WorkflowDelivery{}, domain.Invalid
	}
	var delivery domain.WorkflowDelivery
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if err := checkMainFence(ctx, tx); err != nil {
			return err
		}
		var checksJSON []byte
		err := tx.QueryRow(ctx, `SELECT i.project_id, i.plan_revision,
			i.issue_id, i.issue_key, d.run_id, d.attempt, d.delivery_id,
			d.patch_text, d.patch_sha256, d.checks_json, d.summary, d.delivery_digest,
			(p.status='approved' AND COALESCE(i.current_delivery_id=d.delivery_id, false)),
			i.status, d.review_verdict, d.accepted_at
			FROM bean_v2_deliveries d
			JOIN bean_v2_issues i USING (issue_id)
			JOIN bean_v2_plans p ON p.project_id=i.project_id AND p.revision=i.plan_revision
			JOIN bean_v2_runs r ON r.run_id=d.run_id AND r.kind='execute'
			WHERE i.project_id=$1 AND d.delivery_id=$2 AND p.approved_by='owner'
			AND p.status IN ('approved', 'superseded')`, projectID, deliveryID).Scan(
			&delivery.ProjectID, &delivery.PlanRevision,
			&delivery.IssueID, &delivery.IssueKey, &delivery.RunID, &delivery.Attempt, &delivery.DeliveryID,
			&delivery.PatchText, &delivery.PatchSHA, &checksJSON, &delivery.Summary, &delivery.DeliveryDigest,
			&delivery.Current, &delivery.IssueStatus, &delivery.ReviewVerdict, &delivery.AcceptedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.Missing
		}
		if err != nil {
			return err
		}
		if err := json.Unmarshal(checksJSON, &delivery.Checks); err != nil {
			return domain.BadArtifact
		}
		plan, err := scanWorkflowPlan(tx.QueryRow(ctx, workflowPlanQuery, projectID, delivery.PlanRevision))
		if err != nil {
			return err
		}
		delivery.PlanDigest, delivery.BaseCommit = plan.Digest, plan.Spec.BaseCommit
		return nil
	})
	if err != nil {
		return domain.WorkflowDelivery{}, err
	}
	if err := delivery.Validate(projectID, deliveryID); err != nil {
		return domain.WorkflowDelivery{}, err
	}
	return delivery, nil
}
