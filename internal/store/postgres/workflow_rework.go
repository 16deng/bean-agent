package postgres

import (
	"context"
	"errors"
	"math"
	"strconv"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

// DelegateWorkflowRework queues a new execution without signing the old patch.
// The project lock serializes rework against approval, completion and sign-off.
func (s *Store) DelegateWorkflowRework(ctx context.Context, actor, projectID string, request domain.WorkflowReworkRequest) (domain.WorkflowReworkReceipt, error) {
	if actor != "owner" && actor != "main" {
		return domain.WorkflowReworkReceipt{}, domain.Denied
	}
	if !domain.ValidProjectID(projectID) || request.Validate() != nil {
		return domain.WorkflowReworkReceipt{}, domain.Invalid
	}
	requestDigest := request.PayloadDigest(projectID)
	receipt := domain.WorkflowReworkReceipt{
		WorkflowRunReceipt: domain.WorkflowRunReceipt{ProjectID: projectID, PlanRevision: request.Revision,
			IssueKey: request.IssueKey, IdempotencyKey: request.IdempotencyKey},
		PreviousDeliveryID: request.DeliveryID, PreviousDeliveryDigest: request.DeliveryDigest,
	}
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		if actor == "main" {
			if err := lockThread(ctx, tx); err != nil {
				return err
			}
		}
		if err := lockWorkflowProject(ctx, tx, projectID); err != nil {
			return err
		}
		plan, err := scanWorkflowPlan(tx.QueryRow(ctx, workflowPlanQuery, projectID, request.Revision))
		if errors.Is(err, domain.Missing) || (err == nil && plan.Status == "draft") {
			return domain.Stale
		}
		if err != nil {
			return err
		}
		receipt.PlanDigest = plan.Digest
		var issueState string
		var currentID *string
		var dependencies []string
		err = tx.QueryRow(ctx, `SELECT issue_id,status,current_delivery_id,depends_on FROM bean_v2_issues
			WHERE project_id=$1 AND plan_revision=$2 AND issue_key=$3 FOR UPDATE`,
			projectID, request.Revision, request.IssueKey).Scan(&receipt.IssueID, &issueState, &currentID, &dependencies)
		if errors.Is(err, pgx.ErrNoRows) {
			if plan.Status != "approved" || plan.Digest != request.Digest {
				return domain.Stale
			}
			return domain.Missing
		}
		if err != nil {
			return err
		}
		err = tx.QueryRow(ctx, `SELECT run_id,attempt,kind,request_payload_sha256,upstream_deliveries_json,created_at
			FROM bean_v2_runs WHERE issue_id=$1 AND idempotency_key=$2`, receipt.IssueID, request.IdempotencyKey).
			Scan(&receipt.RunID, &receipt.Attempt, &receipt.Kind, &receipt.RequestPayloadSHA256, &receipt.UpstreamDeliveries, &receipt.CreatedAt)
		if err == nil {
			if receipt.Kind != "execute" || receipt.Attempt < 2 || plan.Digest != request.Digest || receipt.RequestPayloadSHA256 != requestDigest {
				return domain.KeyConflict
			}
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if plan.Status != "approved" || plan.Digest != request.Digest || currentID == nil || *currentID != request.DeliveryID {
			return domain.Stale
		}
		if issueState != "rework" && issueState != "awaiting_accept" {
			return domain.WrongState
		}
		if err := requireUnsignedWorkflowCombination(ctx, tx, projectID, request.Revision); err != nil {
			return err
		}
		attempt, err := workflowReworkAttempt(ctx, tx, receipt.IssueID, issueState, plan.Spec.Reviewer != "", request)
		if err != nil {
			return err
		}
		pins, err := acceptedWorkflowDependencies(ctx, tx, projectID, request.Revision, dependencies, plan.Spec.Acceptor)
		if err != nil {
			return err
		}
		receipt.Attempt, receipt.Kind = attempt, "execute"
		receipt.RunID = "run_" + domain.Hash([]byte(receipt.IssueID+":execute:"+strconv.Itoa(attempt)))
		receipt.RequestPayloadSHA256, receipt.UpstreamDeliveries = requestDigest, pins
		if err := tx.QueryRow(ctx, `INSERT INTO bean_v2_runs
			(run_id,issue_id,attempt,kind,idempotency_key,request_payload_sha256,upstream_deliveries_json,status,created_at)
			VALUES ($1,$2,$3,'execute',$4,$5,$6,'queued',statement_timestamp()) RETURNING created_at`,
			receipt.RunID, receipt.IssueID, receipt.Attempt, receipt.IdempotencyKey, receipt.RequestPayloadSHA256, pins).Scan(&receipt.CreatedAt); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE bean_v2_issues SET status='ready' WHERE issue_id=$1`, receipt.IssueID)
		return err
	})
	if err != nil {
		return domain.WorkflowReworkReceipt{}, err
	}
	receipt.CreatedAt = receipt.CreatedAt.UTC()
	return receipt, nil
}

func workflowReworkAttempt(ctx context.Context, tx pgx.Tx, issueID, issueState string, requiresReview bool, request domain.WorkflowReworkRequest) (int, error) {
	var deliveryDigest, executeRunID string
	var executeAttempt int
	var executor, reviewRunID, verdict *string
	var accepted bool
	err := tx.QueryRow(ctx, `SELECT d.delivery_digest,r.run_id,r.attempt,r.worker_device,d.review_run_id,d.review_verdict,d.accepted_at IS NOT NULL
		FROM bean_v2_deliveries d JOIN bean_v2_runs r ON r.run_id=d.run_id AND r.kind='execute' AND r.status='completed'
		WHERE d.issue_id=$1 AND d.delivery_id=$2 FOR SHARE OF d,r`, issueID, request.DeliveryID).
		Scan(&deliveryDigest, &executeRunID, &executeAttempt, &executor, &reviewRunID, &verdict, &accepted)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, domain.WrongState
	}
	if err != nil {
		return 0, err
	}
	if deliveryDigest != request.DeliveryDigest {
		return 0, domain.Stale
	}
	if accepted {
		return 0, domain.WrongState
	}

	var lastID, kind, runState string
	var lastAttempt int
	var lastDevice, targetID, targetDigest *string
	if err := tx.QueryRow(ctx, `SELECT run_id,attempt,kind,status,worker_device,target_delivery_id,target_delivery_sha256
		FROM bean_v2_runs WHERE issue_id=$1 ORDER BY attempt DESC LIMIT 1 FOR SHARE`, issueID).
		Scan(&lastID, &lastAttempt, &kind, &runState, &lastDevice, &targetID, &targetDigest); err != nil {
		return 0, err
	}
	if runState != "completed" || lastAttempt == math.MaxInt32 {
		return 0, domain.WrongState
	}
	if !requiresReview {
		if issueState != "awaiting_accept" || lastID != executeRunID {
			return 0, domain.WrongState
		}
		return lastAttempt + 1, nil
	}
	wantVerdict := "approved"
	if issueState == "rework" {
		wantVerdict = "rejected"
	}
	if kind != "review" || lastAttempt <= executeAttempt || reviewRunID == nil || *reviewRunID != lastID ||
		verdict == nil || *verdict != wantVerdict || targetID == nil || *targetID != request.DeliveryID ||
		targetDigest == nil || *targetDigest != request.DeliveryDigest || !independentWorkflowDevices(executor, lastDevice) {
		return 0, domain.ReviewRequired
	}
	return lastAttempt + 1, nil
}
