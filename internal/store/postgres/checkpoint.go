package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/project"
	"github.com/jackc/pgx/v5"
)

func recordApprovalCheckpoint(ctx context.Context, tx pgx.Tx, seq int64, plan domain.Plan) error {
	goal := plan.Spec.Goal
	if goal == "" {
		goal = plan.Spec.Title
	}
	content := fmt.Appendf(nil, `# Plan approved

- Discussion %s · event %d
- Plan revision %d · SHA-256 %s
- Acceptance assigned to %s
- Dispatch work under the approved revision.
- Inspect the original plan with bean show %d.

## Approved goal

    %q
`, domain.Thread, seq, plan.Revision, plan.Digest, plan.Spec.Acceptor, plan.Revision, goal)
	_, err := tx.Exec(ctx, `INSERT INTO bean_approval_checkpoints(event_seq,content,digest) VALUES($1,$2,$3)`, seq, content, domain.Hash(content))
	return err
}

func approvalCheckpoint(ctx context.Context, q queryer, seq int64) (domain.ApprovalCheckpoint, error) {
	var receipt domain.ApprovalCheckpoint
	err := q.QueryRow(ctx, `SELECT c.event_seq,e.revision,c.digest,c.state,c.actual_path,c.problem
		FROM bean_approval_checkpoints c JOIN bean_events e ON e.thread_seq=c.event_seq WHERE c.event_seq=$1`, seq).
		Scan(&receipt.Seq, &receipt.Revision, &receipt.Digest, &receipt.State, &receipt.Path, &receipt.Problem)
	if errors.Is(err, pgx.ErrNoRows) {
		err = domain.Missing
	}
	return receipt, err
}

func (s *Store) ApprovalCheckpoint(ctx context.Context, seq int64) (domain.ApprovalCheckpoint, error) {
	var receipt domain.ApprovalCheckpoint
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead}, func(tx pgx.Tx) error {
		if err := checkMainFence(ctx, tx); err != nil {
			return err
		}
		var err error
		receipt, err = approvalCheckpoint(ctx, tx, seq)
		return err
	})
	return receipt, err
}

func (s *Store) RetryApprovalCheckpoint(ctx context.Context, actor string, seq int64) (domain.ApprovalCheckpoint, error) {
	if actor != "owner" {
		return domain.ApprovalCheckpoint{}, domain.Denied
	}
	var receipt domain.ApprovalCheckpoint
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE bean_approval_checkpoints SET state='pending',problem='',retry_at=now()
			WHERE event_seq=$1 AND state='conflict'`, seq); err != nil {
			return err
		}
		var err error
		receipt, err = approvalCheckpoint(ctx, tx, seq)
		return err
	})
	return receipt, err
}

// writeApprovalCheckpoints processes one bounded batch for the bound host.
func (s *Store) writeApprovalCheckpoints(ctx context.Context, host *project.Host) error {
	for range 16 {
		var found bool
		err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
			var seq int64
			var content []byte
			var digest string
			err := tx.QueryRow(ctx, `SELECT c.event_seq,c.content,c.digest
				FROM bean_approval_checkpoints c JOIN bean_thread t ON t.id=$1 AND t.bound_root=$2
				WHERE c.state='pending' AND c.retry_at<=now()
				ORDER BY c.retry_at,c.event_seq LIMIT 1 FOR UPDATE OF c SKIP LOCKED`, domain.Thread, host.Identity()).
				Scan(&seq, &content, &digest)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			found = true

			path, state, problem := publishApprovalCheckpoint(host, seq, content, digest)
			_, err = tx.Exec(ctx, `UPDATE bean_approval_checkpoints
				SET actual_path=$2,state=$3,problem=$4,retry_at=clock_timestamp()+interval '5 seconds'
				WHERE event_seq=$1`, seq, path, state, problem)
			return err
		})
		if err != nil || !found {
			return err
		}
	}
	return nil
}

func publishApprovalCheckpoint(host *project.Host, seq int64, content []byte, digest string) (path, state, problem string) {
	if domain.Hash(content) != digest {
		return "", "conflict", "invalid_checkpoint_digest"
	}
	base := fmt.Sprintf("docs/aw/work/checkpoints/%s/%019d", domain.Thread, seq)
	for _, path := range []string{base + ".md", base + "-aw-" + digest + ".md"} {
		err := host.Publish(path, content)
		if err == nil {
			return path, "written", ""
		}
		if !errors.Is(err, domain.Pending) {
			return "", "pending", "write_unavailable"
		}
	}
	return "", "conflict", "file_conflict"
}

// RunApprovalCheckpointWriter retries durable work on startup and while bound.
func (s *Store) RunApprovalCheckpointWriter(ctx context.Context, host *project.Host) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for ctx.Err() == nil {
		// Recover from an unavailable database on a later tick. Filesystem
		// failures are recorded on the pending receipt for inspection.
		_ = s.writeApprovalCheckpoints(ctx, host)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
