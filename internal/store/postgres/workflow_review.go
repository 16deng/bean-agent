package postgres

import (
	"context"
	"errors"
	"math"
	"strconv"
	"strings"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

// DelegateWorkflowReview queues an independent review of the exact current
// execute delivery. The original execution's upstream inputs stay pinned.
func (s *Store) DelegateWorkflowReview(ctx context.Context, actor, projectID string, request domain.WorkflowReviewRequest) (domain.WorkflowReviewReceipt, error) {
	if actor != "owner" && actor != "main" {
		return domain.WorkflowReviewReceipt{}, domain.Denied
	}
	if !domain.ValidProjectID(projectID) || request.Validate() != nil {
		return domain.WorkflowReviewReceipt{}, domain.Invalid
	}
	requestDigest := request.PayloadDigest(projectID)
	receipt := domain.WorkflowReviewReceipt{WorkflowRunReceipt: domain.WorkflowRunReceipt{
		ProjectID: projectID, PlanRevision: request.Revision, IssueKey: request.IssueKey, IdempotencyKey: request.IdempotencyKey,
	}}
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		plan, err := lockAndReadReviewOrReworkPlan(ctx, tx, actor, projectID, request.Revision)
		if err != nil {
			return err
		}
		receipt.PlanDigest = plan.Digest

		var issueState string
		var currentID *string
		err = tx.QueryRow(ctx, `SELECT issue_id,status,current_delivery_id FROM bean_v2_issues
			WHERE project_id=$1 AND plan_revision=$2 AND issue_key=$3 FOR UPDATE`,
			projectID, request.Revision, request.IssueKey).Scan(&receipt.IssueID, &issueState, &currentID)
		if errors.Is(err, pgx.ErrNoRows) {
			if plan.Status != "approved" || plan.Digest != request.Digest {
				return domain.Stale
			}
			return domain.Missing
		}
		if err != nil {
			return err
		}

		var targetID, targetDigest *string
		err = tx.QueryRow(ctx, `SELECT run_id,attempt,kind,request_payload_sha256,
			target_delivery_id,target_delivery_sha256,upstream_deliveries_json,created_at
			FROM bean_v2_runs WHERE issue_id=$1 AND idempotency_key=$2`, receipt.IssueID, request.IdempotencyKey).
			Scan(&receipt.RunID, &receipt.Attempt, &receipt.Kind, &receipt.RequestPayloadSHA256,
				&targetID, &targetDigest, &receipt.UpstreamDeliveries, &receipt.CreatedAt)
		if err == nil {
			if receipt.Kind != "review" || receipt.RequestPayloadSHA256 != requestDigest || plan.Digest != request.Digest {
				return domain.KeyConflict
			}
			if receipt.Attempt < 2 || targetID == nil || targetDigest == nil ||
				*targetID != request.DeliveryID || *targetDigest != request.DeliveryDigest {
				return domain.BadArtifact
			}
			receipt.TargetDeliveryID, receipt.TargetDeliveryDigest = *targetID, *targetDigest
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if plan.Status != "approved" || plan.Digest != request.Digest || currentID == nil || *currentID != request.DeliveryID {
			return domain.Stale
		}
		if plan.Spec.Reviewer == "" || issueState != "in_review" {
			return domain.WrongState
		}

		var executor *string
		var executionAttempt int
		err = tx.QueryRow(ctx, `SELECT r.attempt,r.worker_device,r.upstream_deliveries_json,d.delivery_digest
			FROM bean_v2_deliveries d JOIN bean_v2_runs r ON r.run_id=d.run_id AND r.kind='execute' AND r.status='completed'
			WHERE d.issue_id=$1 AND d.delivery_id=$2 FOR SHARE OF r,d`, receipt.IssueID, request.DeliveryID).
			Scan(&executionAttempt, &executor, &receipt.UpstreamDeliveries, &receipt.TargetDeliveryDigest)
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.WrongState
		}
		if err != nil {
			return err
		}
		if receipt.TargetDeliveryDigest != request.DeliveryDigest {
			return domain.Stale
		}
		if executor == nil {
			return domain.BadArtifact
		}
		device, generation, _ := strings.Cut(*executor, ":")
		if !domain.ValidRequestKey(device) || !domain.ValidDigest(generation) {
			return domain.BadArtifact
		}
		var latest int
		if err := tx.QueryRow(ctx, `SELECT max(attempt) FROM bean_v2_runs WHERE issue_id=$1`, receipt.IssueID).Scan(&latest); err != nil {
			return err
		}
		if latest != executionAttempt || latest == math.MaxInt32 {
			return domain.WrongState
		}
		receipt.Attempt, receipt.Kind = latest+1, "review"
		receipt.RunID = "run_" + domain.Hash([]byte(receipt.IssueID+":review:"+strconv.Itoa(receipt.Attempt)))
		receipt.TargetDeliveryID = request.DeliveryID
		receipt.RequestPayloadSHA256 = requestDigest
		return tx.QueryRow(ctx, `INSERT INTO bean_v2_runs
			(run_id,issue_id,attempt,kind,idempotency_key,request_payload_sha256,target_delivery_id,target_delivery_sha256,
			 upstream_deliveries_json,status,created_at)
			VALUES ($1,$2,$3,'review',$4,$5,$6,$7,$8,'queued',statement_timestamp()) RETURNING created_at`,
			receipt.RunID, receipt.IssueID, receipt.Attempt, request.IdempotencyKey, requestDigest,
			receipt.TargetDeliveryID, receipt.TargetDeliveryDigest, receipt.UpstreamDeliveries).Scan(&receipt.CreatedAt)
	})
	if err != nil {
		return domain.WorkflowReviewReceipt{}, err
	}
	receipt.CreatedAt = receipt.CreatedAt.UTC()
	return receipt, nil
}

// Take the Main handoff lock before the project lock, as in execute dispatch.
// A superseded plan can still replay a receipt. Each caller checks approval
// and the digest before queuing a new run.
func lockAndReadReviewOrReworkPlan(ctx context.Context, tx pgx.Tx, actor, projectID string, revision int) (domain.WorkflowPlan, error) {
	if actor == "main" {
		if err := lockThread(ctx, tx); err != nil {
			return domain.WorkflowPlan{}, err
		}
	}
	if err := lockWorkflowProject(ctx, tx, projectID); err != nil {
		return domain.WorkflowPlan{}, err
	}
	plan, err := scanWorkflowPlan(tx.QueryRow(ctx, workflowPlanQuery, projectID, revision))
	if errors.Is(err, domain.Missing) || (err == nil && plan.Status == "draft") {
		return domain.WorkflowPlan{}, domain.Stale
	}
	return plan, err
}
