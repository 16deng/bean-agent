package postgres

import (
	"context"
	"errors"
	"math"
	"time"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

const runSteerColumns = `id, project_id, run_id, attempt, issue_id, actor, content, status,
	fallback_reason, created_at, updated_at, delivered_at`

func scanRunSteer(row rowScanner) (domain.RunSteer, error) {
	var steer domain.RunSteer
	var delivered *time.Time
	if err := row.Scan(&steer.ID, &steer.ProjectID, &steer.RunID, &steer.Attempt, &steer.IssueID,
		&steer.Actor, &steer.Text, &steer.Status, &steer.FallbackReason, &steer.CreatedAt,
		&steer.UpdatedAt, &delivered); err != nil {
		return domain.RunSteer{}, err
	}
	steer.CreatedAt = steer.CreatedAt.UTC()
	steer.UpdatedAt = steer.UpdatedAt.UTC()
	if delivered != nil {
		t := delivered.UTC()
		steer.DeliveredAt = &t
	}
	if err := steer.Validate(steer.ProjectID); err != nil {
		return domain.RunSteer{}, domain.BadArtifact
	}
	return steer, nil
}

func normalizedSteerNow(now time.Time) time.Time {
	if now.IsZero() {
		return time.Now().UTC()
	}
	return now.UTC()
}

func validateSteerLookup(projectID, runID string, attempt int) error {
	if !domain.ValidProjectID(projectID) || !domain.ValidRequestKey(runID) ||
		attempt < 1 || attempt > math.MaxInt32 {
		return domain.Invalid
	}
	return nil
}

// CreateRunSteer writes one bounded mid-run steer after locking the parent run
// row. Ended attempts, the per-attempt cap, blocked agents and non-writable
// terminals fail open into fallback_queued instead of rejecting the request.
func (s *Store) CreateRunSteer(ctx context.Context, actor, projectID, runID string, attempt int, req domain.SteerCreateRequest, now time.Time) (domain.RunSteer, error) {
	if actor != "owner" && actor != "main" {
		return domain.RunSteer{}, domain.Denied
	}
	if err := validateSteerLookup(projectID, runID, attempt); err != nil {
		return domain.RunSteer{}, err
	}
	if err := req.Validate(); err != nil {
		return domain.RunSteer{}, err
	}
	now = normalizedSteerNow(now)
	var steer domain.RunSteer
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		var issueID, issueStatus, runStatus, kind string
		var newerAttempt bool
		err := tx.QueryRow(ctx, `SELECT r.issue_id, i.status, r.status, r.kind,
			EXISTS(SELECT 1 FROM bean_v2_runs n WHERE n.issue_id=r.issue_id AND n.attempt > r.attempt)
			FROM bean_v2_runs r JOIN bean_v2_issues i ON i.issue_id=r.issue_id
			WHERE r.run_id=$1 AND r.attempt=$2 AND i.project_id=$3
			FOR UPDATE OF r`, runID, attempt, projectID).
			Scan(&issueID, &issueStatus, &runStatus, &kind, &newerAttempt)
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.Missing
		}
		if err != nil {
			return err
		}
		if kind != "execute" {
			return domain.WrongState
		}
		fallback := ""
		if newerAttempt || (runStatus != "claimed" && runStatus != "running") ||
			(issueStatus != "ready" && issueStatus != "running") {
			fallback = domain.SteerFallbackRunEnded
		}
		if fallback == "" {
			var accepted int
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM run_steers
				WHERE project_id=$1 AND run_id=$2 AND attempt=$3 AND status <> 'fallback_queued'`,
				projectID, runID, attempt).Scan(&accepted); err != nil {
				return err
			}
			if accepted >= domain.MaxRunSteersPerAttempt {
				fallback = domain.SteerFallbackLimitReached
			}
		}
		if fallback == "" {
			var state string
			var rows, cols int
			err := tx.QueryRow(ctx, `SELECT agent_state, pty_rows, pty_cols
				FROM bean_v2_run_status WHERE run_id=$1 AND attempt=$2`, runID, attempt).
				Scan(&state, &rows, &cols)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			if err == nil {
				if state == "blocked" {
					fallback = domain.SteerFallbackAgentBlocked
				} else if rows < 1 || cols < 1 {
					fallback = domain.SteerFallbackUnsafe
				}
			}
		}
		status := domain.SteerStatusQueued
		if fallback != "" {
			status = domain.SteerStatusFallbackQueued
		}
		steer, err = scanRunSteer(tx.QueryRow(ctx, `INSERT INTO run_steers
			(project_id, run_id, attempt, issue_id, actor, content, status, fallback_reason, created_at, updated_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$9)
			RETURNING `+runSteerColumns,
			projectID, runID, attempt, issueID, actor, req.Text, status, fallback, now))
		return err
	})
	if err != nil {
		return domain.RunSteer{}, err
	}
	return steer, nil
}

func (s *Store) runAttemptExists(ctx context.Context, projectID, runID string, attempt int) error {
	var exists int
	err := s.Pool.QueryRow(ctx, `SELECT 1 FROM bean_v2_runs r JOIN bean_v2_issues i ON i.issue_id=r.issue_id
		WHERE r.run_id=$1 AND r.attempt=$2 AND i.project_id=$3`, runID, attempt, projectID).Scan(&exists)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Missing
	}
	return err
}

// ListRunSteers returns bounded steering history for one execute attempt.
func (s *Store) ListRunSteers(ctx context.Context, actor, projectID, runID string, attempt int) ([]domain.RunSteer, error) {
	if actor != "owner" && actor != "main" {
		return nil, domain.Denied
	}
	if err := validateSteerLookup(projectID, runID, attempt); err != nil {
		return nil, err
	}
	if err := s.runAttemptExists(ctx, projectID, runID, attempt); err != nil {
		return nil, err
	}
	rows, err := s.Pool.Query(ctx, `SELECT `+runSteerColumns+` FROM run_steers
		WHERE project_id=$1 AND run_id=$2 AND attempt=$3
		ORDER BY id ASC LIMIT $4`, projectID, runID, attempt, domain.MaxRunSteerList)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	steers := make([]domain.RunSteer, 0)
	for rows.Next() {
		steer, err := scanRunSteer(rows)
		if err != nil {
			return nil, err
		}
		steers = append(steers, steer)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return steers, nil
}

// PendingRunSteers returns queued steers for the authenticated worker attempt
// in FIFO order. It shares the execute authority checks with heartbeats.
func (s *Store) PendingRunSteers(ctx context.Context, ticket, projectID string, request domain.WorkflowStartRequest, admit func(domain.WorkflowClaimScope) bool) ([]domain.RunSteer, error) {
	if err := validateWorkflowExecutionRequest(ticket, projectID, request, admit); err != nil {
		return nil, err
	}
	steers := make([]domain.RunSteer, 0)
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		execution, err := lockWorkflowExecution(ctx, tx, ticket, projectID, request, admit)
		if err != nil {
			return err
		}
		if !execution.running() {
			return domain.WrongState
		}
		rows, err := tx.Query(ctx, `SELECT `+runSteerColumns+` FROM run_steers
			WHERE project_id=$1 AND run_id=$2 AND attempt=$3 AND status='queued'
			ORDER BY id ASC LIMIT $4`, projectID, request.RunID, request.Attempt, domain.MaxRunSteersPerAttempt)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			steer, err := scanRunSteer(rows)
			if err != nil {
				return err
			}
			steers = append(steers, steer)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	return steers, nil
}

// ReportRunSteerState records the worker's honest delivery state under the
// shared workflow admission policy. A steer that left queued never changes
// into a different terminal delivery state.
func (s *Store) ReportRunSteerState(ctx context.Context, ticket, projectID string, request domain.WorkflowStartRequest, steerID int64, req domain.SteerStateRequest, now time.Time, admit func(domain.WorkflowClaimScope) bool) (domain.RunSteer, error) {
	if err := validateWorkflowExecutionRequest(ticket, projectID, request, admit); err != nil {
		return domain.RunSteer{}, err
	}
	if steerID < 1 || req.Validate() != nil {
		return domain.RunSteer{}, domain.Invalid
	}
	now = normalizedSteerNow(now)
	var steer domain.RunSteer
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		if _, err := lockWorkflowExecution(ctx, tx, ticket, projectID, request, admit); err != nil {
			return err
		}
		current, err := scanRunSteer(tx.QueryRow(ctx, `SELECT `+runSteerColumns+` FROM run_steers
			WHERE id=$1 AND project_id=$2 AND run_id=$3 AND attempt=$4 FOR UPDATE`,
			steerID, projectID, request.RunID, request.Attempt))
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.Missing
		}
		if err != nil {
			return err
		}
		if current.Status != domain.SteerStatusQueued {
			if current.Status == req.Status &&
				(req.Status != domain.SteerStatusFallbackQueued || current.FallbackReason == req.FallbackReason) {
				steer = current
				return nil
			}
			return domain.WrongState
		}
		switch req.Status {
		case domain.SteerStatusWrittenToPTY:
			steer, err = scanRunSteer(tx.QueryRow(ctx, `UPDATE run_steers
				SET status='written_to_pty', delivered_at=$2, updated_at=$2
				WHERE id=$1 RETURNING `+runSteerColumns, steerID, now))
		case domain.SteerStatusDeliveryUnknown:
			steer, err = scanRunSteer(tx.QueryRow(ctx, `UPDATE run_steers
				SET status='delivery_unknown', updated_at=$2
				WHERE id=$1 RETURNING `+runSteerColumns, steerID, now))
		case domain.SteerStatusFallbackQueued:
			steer, err = scanRunSteer(tx.QueryRow(ctx, `UPDATE run_steers
				SET status='fallback_queued', fallback_reason=$2, updated_at=$3
				WHERE id=$1 RETURNING `+runSteerColumns, steerID, req.FallbackReason, now))
		default:
			return domain.Invalid
		}
		return err
	})
	if err != nil {
		return domain.RunSteer{}, err
	}
	return steer, nil
}
