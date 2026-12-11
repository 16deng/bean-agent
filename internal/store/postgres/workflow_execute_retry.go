package postgres

import (
	"context"
	"errors"
	"math"
	"slices"
	"strconv"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

// RetryWorkflowExecute records the owner's stopped-worker observation and
// queues the next execute attempt with the exact original accepted inputs.
func (s *Store) RetryWorkflowExecute(ctx context.Context, actor, projectID string, r domain.WorkflowExecuteRetryRequest) (domain.WorkflowExecuteRetryReceipt, error) {
	if actor != "owner" {
		return domain.WorkflowExecuteRetryReceipt{}, domain.Denied
	}
	if !domain.ValidProjectID(projectID) || r.Validate() != nil {
		return domain.WorkflowExecuteRetryReceipt{}, domain.Invalid
	}
	digest := r.PayloadDigest(projectID)
	receipt := domain.WorkflowExecuteRetryReceipt{WorkflowRunReceipt: domain.WorkflowRunReceipt{
		ProjectID: projectID, PlanRevision: r.Revision, IssueKey: r.IssueKey, IdempotencyKey: r.IdempotencyKey,
	}}
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		if err := lockWorkflowProject(ctx, tx, projectID); err != nil {
			return err
		}
		plan, err := scanWorkflowPlan(tx.QueryRow(ctx, workflowPlanQuery, projectID, r.Revision))
		if errors.Is(err, domain.Missing) || (err == nil && (plan.ApprovedBy == nil || *plan.ApprovedBy != "owner" || plan.Status == "draft")) {
			return domain.Stale
		}
		if err != nil {
			return err
		}
		receipt.PlanDigest = plan.Digest
		index := slices.IndexFunc(plan.Spec.Issues, func(issue domain.WorkflowIssueSpec) bool { return issue.IssueKey == r.IssueKey })
		if index < 0 {
			return domain.Missing
		}
		frozen := plan.Spec.Issues[index]
		var issueStatus string
		var matchesFrozen bool
		err = tx.QueryRow(ctx, `SELECT issue_id,status,
			parent_issue_key IS NOT DISTINCT FROM NULLIF($4,'') AND title=$5 AND role=$6
			AND depends_on=$7 AND write_paths=$8 AND checks_json=$9::jsonb
			AND COALESCE(knowledge_manifest,'null'::jsonb)=COALESCE($10::jsonb,'null'::jsonb)
			FROM bean_v2_issues WHERE project_id=$1 AND plan_revision=$2 AND issue_key=$3 FOR UPDATE`,
			projectID, r.Revision, r.IssueKey, frozen.ParentIssueKey, frozen.Title, frozen.Role,
			frozen.DependsOn, frozen.WritePaths, frozen.ChecksResolved, frozen.KnowledgeManifest).
			Scan(&receipt.IssueID, &issueStatus, &matchesFrozen)
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.Missing
		}
		if err != nil {
			return err
		}

		// The original durable receipt remains available after later activity.
		found, err := replayWorkflowExecuteRetry(ctx, tx, r, digest, &receipt)
		if found || err != nil {
			return err
		}
		if plan.Status != "approved" || plan.Digest != r.Digest || plan.Spec.BaseCommit != r.BaseCommit {
			return domain.Stale
		}
		if !matchesFrozen {
			return domain.BadArtifact
		}
		if issueStatus != "needs_check" {
			return domain.WrongState
		}

		var priorRun, priorKind, priorStatus string
		var priorAttempt int
		var priorPins []domain.WorkflowUpstreamDelivery
		err = tx.QueryRow(ctx, `SELECT run_id,attempt,kind,status,upstream_deliveries_json
			FROM bean_v2_runs WHERE issue_id=$1 ORDER BY attempt DESC LIMIT 1 FOR UPDATE`, receipt.IssueID).
			Scan(&priorRun, &priorAttempt, &priorKind, &priorStatus, &priorPins)
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.Missing
		}
		if err != nil {
			return err
		}
		if priorRun != r.PreviousRunID || priorAttempt != r.PreviousAttempt {
			return domain.WrongAttempt
		}
		if priorKind != "execute" || priorStatus != "needs_check" || priorAttempt == math.MaxInt32 {
			return domain.WrongState
		}
		pins, err := acceptedWorkflowDependencies(ctx, tx, projectID, r.Revision, frozen.DependsOn, plan.Spec.Acceptor)
		if err != nil {
			return err
		}
		if !slices.Equal(priorPins, pins) {
			return domain.BadArtifact
		}

		receipt.Attempt, receipt.Kind = priorAttempt+1, "execute"
		receipt.RunID = "run_" + domain.Hash([]byte(receipt.IssueID+":execute:"+strconv.Itoa(receipt.Attempt)))
		receipt.RequestPayloadSHA256, receipt.UpstreamDeliveries = digest, pins
		receipt.BaseCommit, receipt.PreviousRunID, receipt.PreviousAttempt = plan.Spec.BaseCommit, priorRun, priorAttempt
		receipt.StoppedEvidence, receipt.CheckedBy = r.StoppedEvidence, actor
		if err := tx.QueryRow(ctx, `INSERT INTO bean_v2_runs
			(run_id,issue_id,attempt,kind,idempotency_key,request_payload_sha256,upstream_deliveries_json,status,created_at)
			VALUES ($1,$2,$3,'execute',$4,$5,$6,'queued',statement_timestamp()) RETURNING created_at`,
			receipt.RunID, receipt.IssueID, receipt.Attempt, receipt.IdempotencyKey, digest, pins).Scan(&receipt.CreatedAt); err != nil {
			return err
		}
		receipt.CheckedAt = receipt.CreatedAt
		if _, err := tx.Exec(ctx, `INSERT INTO bean_v2_execute_retry_receipts
			(previous_run_id,issue_id,previous_attempt,next_run_id,next_attempt,base_commit,stopped_evidence,checked_by,checked_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)`, priorRun, receipt.IssueID, priorAttempt, receipt.RunID, receipt.Attempt,
			receipt.BaseCommit, receipt.StoppedEvidence, receipt.CheckedBy, receipt.CheckedAt); err != nil {
			return err
		}
		updated, err := tx.Exec(ctx, `UPDATE bean_v2_issues SET status='ready' WHERE issue_id=$1`, receipt.IssueID)
		if err != nil {
			return err
		}
		if updated.RowsAffected() != 1 {
			return domain.BadArtifact
		}
		return nil
	})
	if err != nil {
		return domain.WorkflowExecuteRetryReceipt{}, err
	}
	receipt.CreatedAt, receipt.CheckedAt = receipt.CreatedAt.UTC(), receipt.CheckedAt.UTC()
	return receipt, nil
}

func replayWorkflowExecuteRetry(ctx context.Context, tx pgx.Tx, request domain.WorkflowExecuteRetryRequest, digest string,
	receipt *domain.WorkflowExecuteRetryReceipt) (bool, error) {
	err := tx.QueryRow(ctx, `SELECT run_id,attempt,kind,request_payload_sha256,upstream_deliveries_json,created_at
		FROM bean_v2_runs WHERE issue_id=$1 AND idempotency_key=$2`, receipt.IssueID, receipt.IdempotencyKey).
		Scan(&receipt.RunID, &receipt.Attempt, &receipt.Kind, &receipt.RequestPayloadSHA256, &receipt.UpstreamDeliveries, &receipt.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if receipt.RequestPayloadSHA256 != digest || receipt.Kind != "execute" || receipt.PlanDigest != request.Digest {
		return true, domain.KeyConflict
	}
	err = tx.QueryRow(ctx, `SELECT base_commit,previous_run_id,previous_attempt,stopped_evidence,checked_by,checked_at
		FROM bean_v2_execute_retry_receipts WHERE issue_id=$1 AND next_run_id=$2 AND next_attempt=$3`,
		receipt.IssueID, receipt.RunID, receipt.Attempt).
		Scan(&receipt.BaseCommit, &receipt.PreviousRunID, &receipt.PreviousAttempt, &receipt.StoppedEvidence, &receipt.CheckedBy, &receipt.CheckedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return true, domain.BadArtifact
	}
	if err != nil {
		return true, err
	}
	if receipt.BaseCommit != request.BaseCommit || receipt.PreviousRunID != request.PreviousRunID || receipt.PreviousAttempt != request.PreviousAttempt ||
		receipt.StoppedEvidence != request.StoppedEvidence || receipt.CheckedBy != "owner" || !receipt.CheckedAt.Equal(receipt.CreatedAt) {
		return true, domain.BadArtifact
	}
	return true, nil
}
