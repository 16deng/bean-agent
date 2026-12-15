package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

func (s *Store) AcceptWorkflowDelivery(ctx context.Context, actor, projectID, deliveryID, digest string) (domain.WorkflowAcceptanceReceipt, error) {
	if actor != "owner" && actor != "main" {
		return domain.WorkflowAcceptanceReceipt{}, domain.Denied
	}
	if !domain.ValidProjectID(projectID) || !domain.ValidRequestKey(deliveryID) || !domain.ValidDigest(digest) {
		return domain.WorkflowAcceptanceReceipt{}, domain.Invalid
	}
	receipt := domain.WorkflowAcceptanceReceipt{ProjectID: projectID, DeliveryID: deliveryID}
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		// Serialize main authorization with credential handoff and all workflow writes with the project.
		if actor == "main" {
			if err := lockThread(ctx, tx); err != nil {
				return err
			}
		}
		if err := lockWorkflowProject(ctx, tx, projectID); err != nil {
			return err
		}

		var issueKey, issueState, runState, patchSHA string
		var currentID, acceptedBy, reviewRunID, verdict, executor *string
		var acceptedAt *time.Time
		var checks []byte
		var evidence domain.WorkflowDeliveryEvidence
		err := tx.QueryRow(ctx, `SELECT i.plan_revision, i.issue_id, i.issue_key, i.status, i.current_delivery_id,
			r.run_id, r.attempt, r.status, r.worker_device,
			d.delivery_digest, d.patch_sha256, d.patch_text, d.checks_json, d.summary,
			d.review_run_id, d.review_verdict, d.accepted_by, d.accepted_at
			FROM bean_v2_deliveries d
			JOIN bean_v2_issues i USING (issue_id)
			JOIN bean_v2_runs r ON r.run_id=d.run_id AND r.kind='execute'
			WHERE i.project_id=$1 AND d.delivery_id=$2 FOR UPDATE OF i, r, d`, projectID, deliveryID).Scan(
			&receipt.PlanRevision, &receipt.IssueID, &issueKey, &issueState, &currentID,
			&receipt.RunID, &receipt.Attempt, &runState, &executor,
			&receipt.DeliveryDigest, &patchSHA, &evidence.PatchText, &checks, &evidence.Summary,
			&reviewRunID, &verdict, &acceptedBy, &acceptedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.Missing
		}
		if err != nil {
			return err
		}
		plan, err := scanWorkflowPlan(tx.QueryRow(ctx, workflowPlanQuery, projectID, receipt.PlanRevision))
		if err != nil {
			return err
		}
		if actor == "main" && plan.Spec.Acceptor != "main" {
			return domain.Denied
		}
		if plan.Status != "approved" || currentID == nil || *currentID != deliveryID || receipt.DeliveryDigest != digest {
			return domain.Stale
		}
		receipt.PlanDigest = plan.Digest
		if runState != "completed" || (issueState != "awaiting_accept" && issueState != "accepted") {
			return domain.WrongState
		}
		if json.Unmarshal(checks, &evidence.Checks) != nil {
			return domain.BadArtifact
		}
		expectedPatch, expectedDigest, err := evidence.Digests()
		if err != nil || expectedPatch != patchSHA || expectedDigest != digest {
			return domain.BadArtifact
		}
		if plan.Spec.Reviewer != "" {
			if err := checkWorkflowAcceptanceReview(ctx, tx, receipt, reviewRunID, verdict, executor); err != nil {
				return err
			}
		}
		if issueState == "accepted" {
			if acceptedAt == nil || acceptedBy == nil || (*acceptedBy != "owner" && *acceptedBy != plan.Spec.Acceptor) {
				return domain.BadArtifact
			}
			receipt.AcceptedBy, receipt.AcceptedAt = *acceptedBy, acceptedAt.UTC()
			return receipt.Validate(projectID, deliveryID, digest)
		}
		if acceptedAt != nil || acceptedBy != nil {
			return domain.BadArtifact
		}
		receipt.AcceptedBy = actor
		if err := tx.QueryRow(ctx, `UPDATE bean_v2_deliveries SET accepted_by=$2, accepted_at=statement_timestamp()
			WHERE delivery_id=$1 RETURNING accepted_at`, deliveryID, actor).Scan(&receipt.AcceptedAt); err != nil {
			return err
		}
		receipt.AcceptedAt = receipt.AcceptedAt.UTC()
		if err := receipt.Validate(projectID, deliveryID, digest); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE bean_v2_issues SET status='accepted' WHERE issue_id=$1`, receipt.IssueID); err != nil {
			return err
		}
		// Every dependency must point to a currently signed delivery in the same frozen plan.
		_, err = tx.Exec(ctx, `UPDATE bean_v2_issues downstream SET status='ready'
			WHERE downstream.project_id=$1 AND downstream.plan_revision=$2 AND downstream.status='pending'
				AND $3=ANY(downstream.depends_on)
				AND NOT EXISTS (
					SELECT 1 FROM unnest(downstream.depends_on) AS dependency(issue_key)
					WHERE NOT EXISTS (
						SELECT 1 FROM bean_v2_issues upstream
						JOIN bean_v2_deliveries delivery
							ON delivery.issue_id=upstream.issue_id AND delivery.delivery_id=upstream.current_delivery_id
						WHERE upstream.project_id=$1 AND upstream.plan_revision=$2 AND upstream.issue_key=dependency.issue_key
							AND upstream.status='accepted' AND delivery.accepted_at IS NOT NULL
							AND (delivery.accepted_by='owner' OR ($4='main' AND delivery.accepted_by='main'))
					)
				)`, projectID, receipt.PlanRevision, issueKey, plan.Spec.Acceptor)
		return err
	})
	if err != nil {
		return domain.WorkflowAcceptanceReceipt{}, err
	}
	return receipt, nil
}

func checkWorkflowAcceptanceReview(ctx context.Context, tx pgx.Tx, receipt domain.WorkflowAcceptanceReceipt, reviewRunID, verdict, executor *string) error {
	if reviewRunID == nil || verdict == nil || *verdict != "approved" || executor == nil {
		return domain.ReviewRequired
	}
	var reviewer *string
	err := tx.QueryRow(ctx, `SELECT worker_device FROM bean_v2_runs
		WHERE issue_id=$1 AND run_id=$2 AND kind='review' AND status='completed' AND attempt>$3
			AND target_delivery_id=$4 AND target_delivery_sha256=$5 FOR SHARE`,
		receipt.IssueID, *reviewRunID, receipt.Attempt, receipt.DeliveryID, receipt.DeliveryDigest).Scan(&reviewer)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.ReviewRequired
	}
	if err != nil {
		return err
	}
	if !independentWorkflowDevices(executor, reviewer) {
		return domain.ReviewRequired
	}
	return nil
}

func independentWorkflowDevices(executor, reviewer *string) bool {
	if executor == nil || reviewer == nil {
		return false
	}
	executorID, executorGeneration, _ := strings.Cut(*executor, ":")
	reviewerID, reviewerGeneration, _ := strings.Cut(*reviewer, ":")
	return executorID != reviewerID && domain.ValidRequestKey(executorID) && domain.ValidDigest(executorGeneration) &&
		domain.ValidRequestKey(reviewerID) && domain.ValidDigest(reviewerGeneration)
}
