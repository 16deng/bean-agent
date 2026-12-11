package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

// MaxWorkflowLossScanBatch bounds the number of candidates checked by a scan.
const MaxWorkflowLossScanBatch = 100

// WorkflowLostAttempt identifies a committed needs_check transition.
type WorkflowLostAttempt struct {
	ProjectID       string
	PlanRevision    int
	PlanDigest      string
	IssueID         string
	RunID           string
	Attempt         int
	Kind            string
	LastHeartbeatAt time.Time
}

type workflowLossCandidate struct {
	WorkflowLostAttempt
	Lifecycle    string
	Harness      string
	TargetID     *string
	TargetDigest *string
}

// Both the batch selection and the recheck use the same current-attempt scope.
const workflowLossScope = `FROM bean_v2_runs r JOIN bean_v2_issues i USING(issue_id)
	JOIN bean_v2_plans p ON p.project_id=i.project_id AND p.revision=i.plan_revision
	WHERE p.status='approved' AND p.approved_by='owner' AND r.status='running'
		AND NULLIF(r.worker_device,'') IS NOT NULL AND NULLIF(r.harness,'') IS NOT NULL
		AND isfinite(r.last_heartbeat_at)
		AND NOT EXISTS (SELECT 1 FROM bean_v2_runs newer WHERE newer.issue_id=r.issue_id AND newer.attempt>r.attempt)
		AND ((r.kind='execute' AND i.status='running') OR (r.kind='review' AND i.status='in_review' AND EXISTS (
			SELECT 1 FROM bean_v2_deliveries d JOIN bean_v2_runs e ON e.run_id=d.run_id
			WHERE d.issue_id=i.issue_id AND d.delivery_id=i.current_delivery_id
				AND d.delivery_id=r.target_delivery_id AND d.delivery_digest=r.target_delivery_sha256
				AND e.kind='execute' AND e.status='completed' AND e.attempt<r.attempt
				AND d.review_run_id IS NULL AND d.review_verdict IS NULL AND d.accepted_at IS NULL
		)))`

// ScanWorkflowLoss checks up to limit candidates, oldest heartbeat first. The
// limit is between one and MaxWorkflowLossScanBatch, and grace must be positive.
// The result includes committed transitions made before any later error.
func (s *Store) ScanWorkflowLoss(ctx context.Context, grace time.Duration, limit int) ([]WorkflowLostAttempt, error) {
	if grace <= 0 || limit < 1 || limit > MaxWorkflowLossScanBatch {
		return nil, domain.Invalid
	}
	// Round up to PostgreSQL's timestamp precision to preserve the full grace.
	micros := grace.Microseconds()
	if grace%time.Microsecond != 0 {
		micros++
	}
	interval := pgtype.Interval{Microseconds: micros, Valid: true}
	rows, err := s.Pool.Query(ctx, `SELECT i.project_id,i.plan_revision,p.digest,i.issue_id,r.run_id,r.attempt,r.kind,
		r.last_heartbeat_at,r.worker_device,r.harness,r.target_delivery_id,r.target_delivery_sha256 `+workflowLossScope+`
		AND r.last_heartbeat_at < statement_timestamp() - $1::interval
		ORDER BY r.last_heartbeat_at,r.run_id COLLATE "C" LIMIT $2`, interval, limit)
	if err != nil {
		return nil, err
	}
	candidates, err := pgx.CollectRows(rows, pgx.RowToStructByPos[workflowLossCandidate])
	if err != nil {
		return nil, err
	}
	lost := make([]WorkflowLostAttempt, 0, len(candidates))
	for _, c := range candidates {
		marked, err := s.markWorkflowLoss(ctx, c)
		if err != nil {
			return lost, err
		}
		if marked {
			c.LastHeartbeatAt = c.LastHeartbeatAt.UTC()
			lost = append(lost, c.WorkflowLostAttempt)
		}
	}
	return lost, nil
}

func (s *Store) markWorkflowLoss(ctx context.Context, c workflowLossCandidate) (bool, error) {
	marked := false
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		// Heartbeat, completion, and supersession share this lock. Check the
		// same expired snapshot on a fresh statement after acquiring it.
		if err := lockWorkflowProject(ctx, tx, c.ProjectID); err != nil {
			return err
		}
		var runID string
		err := tx.QueryRow(ctx, `SELECT r.run_id `+workflowLossScope+`
			AND i.project_id=$1 AND i.plan_revision=$2 AND p.digest=$3 AND i.issue_id=$4
			AND r.run_id=$5 AND r.attempt=$6 AND r.kind=$7 AND r.last_heartbeat_at=$8
			AND r.worker_device=$9 AND r.harness=$10
			AND r.target_delivery_id IS NOT DISTINCT FROM $11 AND r.target_delivery_sha256 IS NOT DISTINCT FROM $12
			FOR UPDATE OF i,r`, c.ProjectID, c.PlanRevision, c.PlanDigest, c.IssueID, c.RunID, c.Attempt, c.Kind,
			c.LastHeartbeatAt, c.Lifecycle, c.Harness, c.TargetID, c.TargetDigest).Scan(&runID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		run, err := tx.Exec(ctx, `UPDATE bean_v2_runs SET status='needs_check' WHERE run_id=$1`, runID)
		if err != nil {
			return err
		}
		issue, err := tx.Exec(ctx, `UPDATE bean_v2_issues SET status='needs_check' WHERE issue_id=$1`, c.IssueID)
		if err != nil {
			return err
		}
		if run.RowsAffected() != 1 || issue.RowsAffected() != 1 {
			return domain.BadArtifact
		}
		marked = true
		return nil
	})
	return marked && err == nil, err
}
