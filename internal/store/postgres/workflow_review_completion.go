package postgres

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

// CompleteWorkflowReview records the decision for one exact review attempt.
// Lost or superseded attempts retain their result without changing the issue.
func (s *Store) CompleteWorkflowReview(ctx context.Context, ticket string, c domain.WorkflowReviewCompletion) (domain.WorkflowReviewCompletionReceipt, error) {
	if !domain.ValidDigest(ticket) {
		return domain.WorkflowReviewCompletionReceipt{}, domain.InvalidDeviceTicket
	}
	payload, err := c.Digest()
	if err != nil {
		return domain.WorkflowReviewCompletionReceipt{}, err
	}
	receipt := domain.WorkflowReviewCompletionReceipt{
		ProjectID: c.ProjectID, PlanRevision: c.PlanRevision, PlanDigest: c.PlanDigest,
		IssueID: c.IssueID, RunID: c.RunID, Attempt: c.Attempt, CompletionKey: c.CompletionKey,
		DeliveryID: c.DeliveryID, DeliveryDigest: c.DeliveryDigest, Verdict: c.Verdict, PayloadSHA: payload,
	}
	err = pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		device, generation, err := lockWorkflowDevice(ctx, tx, ticket)
		if err != nil {
			return err
		}
		lifecycle := device + ":" + generation
		if err := lockWorkflowProject(ctx, tx, c.ProjectID); err != nil {
			return err
		}
		plan, err := scanWorkflowPlan(tx.QueryRow(ctx, workflowPlanQuery, c.ProjectID, c.PlanRevision))
		if err != nil {
			return err
		}
		if plan.Digest != c.PlanDigest || plan.ApprovedBy == nil || plan.Spec.Reviewer == "" ||
			(plan.Status != "approved" && plan.Status != "superseded") {
			return domain.Stale
		}

		var targetID, targetDigest, runStatus, issueStatus string
		var executor, reviewer, harness, currentID *string
		var executeAttempt int
		var decided bool
		err = tx.QueryRow(ctx, `SELECT r.target_delivery_id,r.target_delivery_sha256,r.status,r.worker_device,r.harness,
			i.status,i.current_delivery_id,e.worker_device,e.attempt,
			(d.review_run_id IS NOT NULL OR d.review_verdict IS NOT NULL OR d.accepted_at IS NOT NULL)
			FROM bean_v2_runs r JOIN bean_v2_issues i USING(issue_id)
			JOIN bean_v2_deliveries d ON d.issue_id=i.issue_id AND d.delivery_id=r.target_delivery_id
			JOIN bean_v2_runs e ON e.run_id=d.run_id AND e.kind='execute' AND e.status='completed'
			WHERE i.project_id=$1 AND i.plan_revision=$2 AND i.issue_id=$3 AND r.run_id=$4 AND r.attempt=$5
				AND r.kind='review' FOR UPDATE OF i,r,d`, c.ProjectID, c.PlanRevision, c.IssueID, c.RunID, c.Attempt).
			Scan(&targetID, &targetDigest, &runStatus, &reviewer, &harness,
				&issueStatus, &currentID, &executor, &executeAttempt, &decided)
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.Missing
		}
		if err != nil {
			return err
		}
		if reviewer == nil || *reviewer != lifecycle || harness == nil || !domain.ValidRequestKey(*harness) {
			return domain.Denied
		}
		if executor == nil || executeAttempt >= c.Attempt {
			return domain.BadArtifact
		}
		executingDevice, executingGeneration, _ := strings.Cut(*executor, ":")
		if !domain.ValidRequestKey(executingDevice) || !domain.ValidDigest(executingGeneration) {
			return domain.BadArtifact
		}
		if executingDevice == device {
			return domain.Denied
		}

		var storedKey, storedPayload, storedVerdict, storedDevice string
		err = tx.QueryRow(ctx, `SELECT completion_key,payload_sha256,verdict,worker_device,archived,recorded_at
			FROM bean_v2_review_receipts WHERE run_id=$1`, c.RunID).
			Scan(&storedKey, &storedPayload, &storedVerdict, &storedDevice, &receipt.Archived, &receipt.RecordedAt)
		if err == nil {
			if storedKey != c.CompletionKey || storedPayload != payload {
				return domain.KeyConflict
			}
			if storedVerdict != c.Verdict || storedDevice != lifecycle || targetID != c.DeliveryID || targetDigest != c.DeliveryDigest {
				return domain.BadArtifact
			}
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if targetID != c.DeliveryID || targetDigest != c.DeliveryDigest {
			return domain.Stale
		}
		receipt.Archived = runStatus == "needs_check" || (runStatus == "running" && plan.Status == "superseded")
		if !receipt.Archived {
			if runStatus != "running" || issueStatus != "in_review" || currentID == nil || *currentID != targetID || decided {
				return domain.WrongState
			}
			var laterRun bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM bean_v2_runs WHERE issue_id=$1 AND attempt>$2)`,
				c.IssueID, c.Attempt).Scan(&laterRun); err != nil {
				return err
			}
			if laterRun {
				return domain.WrongState
			}
		}
		if err := tx.QueryRow(ctx, `INSERT INTO bean_v2_review_receipts
			(run_id,issue_id,attempt,delivery_id,delivery_digest,completion_key,payload_sha256,verdict,reason,worker_device,archived,recorded_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,statement_timestamp()) RETURNING recorded_at`,
			c.RunID, c.IssueID, c.Attempt, c.DeliveryID, c.DeliveryDigest,
			c.CompletionKey, payload, c.Verdict, c.Reason, lifecycle, receipt.Archived).Scan(&receipt.RecordedAt); err != nil {
			return err
		}
		if receipt.Archived {
			return nil
		}
		if _, err := tx.Exec(ctx, `UPDATE bean_v2_runs SET status='completed' WHERE run_id=$1`, c.RunID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE bean_v2_deliveries SET review_run_id=$2,review_verdict=$3,review_reason=$4,reviewed_by=$5
			WHERE delivery_id=$1`, c.DeliveryID, c.RunID, c.Verdict, c.Reason, lifecycle); err != nil {
			return err
		}
		next := "awaiting_accept"
		if c.Verdict == "rejected" {
			next = "rework"
		}
		if _, err := tx.Exec(ctx, `UPDATE bean_v2_issues SET status=$2 WHERE issue_id=$1`, c.IssueID, next); err != nil {
			return err
		}
		if c.Verdict == "rejected" {
			now := time.Now().UTC()
			if _, _, err := createInboxItemTx(ctx, tx, c.ProjectID, domain.InboxCreateRequest{
				IssueID: c.IssueID, Kind: domain.InboxKindReviewFailed,
				DedupeKey: fmt.Sprintf("review_fail:%s:%d", c.IssueID, plan.Revision),
				Title:     "Review rejected", Summary: "Independent review rejected this delivery; see the review reason.",
			}, now); err != nil {
				return err
			}
			if _, err := wakeInboxItemsForIssueTx(ctx, tx, c.ProjectID, c.IssueID, now); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return domain.WorkflowReviewCompletionReceipt{}, err
	}
	receipt.RecordedAt = receipt.RecordedAt.UTC()
	return receipt, nil
}
