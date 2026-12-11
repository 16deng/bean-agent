package postgres

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/project"
	"github.com/jackc/pgx/v5"
)

const checkpointDir = "docs/aw/work/checkpoints/" + domain.Thread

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
	return saveCheckpoint(ctx, tx, seq, content)
}

func recordDeliveryCheckpoint(ctx context.Context, tx pgx.Tx, v record, actor string, review *domain.Review) error {
	var kind, heading string
	var decision []byte
	if review != nil {
		kind, heading = "review.changes_requested", "Delivery returned for changes"
		decision = fmt.Appendf(nil, `- Prepare a replacement under the same Issue and have it reviewed before acceptance.
- Inspect this decision with bean review-status %d.
`, v.Run)
		decision = appendCheckpointText(decision, "Review reason", review.Reason)
		decision = appendCheckpointText(decision, "Review evidence", review.Evidence)
	} else {
		kind, heading = "accepted", "Delivery accepted"
		decision = fmt.Appendf(nil, "- Acceptance is recorded for this exact version. Inspect it with bean delivery %d.\n", v.Run)
		if v.ActualPath == v.Spec.Path {
			// Original-path delivery can replace this file on a later Run.
			decision = fmt.Appendf(decision, "- [Signed report snapshot](#signed-report-snapshot) from %q\n", v.ActualPath)
			decision = appendCheckpointText(decision, "Signed report snapshot", string(v.Candidate))
		} else {
			rel, err := filepath.Rel(checkpointDir, v.ActualPath)
			if err != nil {
				return err
			}
			link := url.URL{Path: filepath.ToSlash(rel)}
			decision = fmt.Appendf(decision, "- [Accepted delivery](<%s>)\n", link.EscapedPath())
		}
	}

	var digest string
	if err := tx.QueryRow(ctx, `SELECT digest FROM bean_context_specs WHERE revision=$1`, v.Revision).Scan(&digest); err != nil {
		return err
	}
	var seq int64
	if err := tx.QueryRow(ctx, `INSERT INTO bean_events(revision,run_id,kind,actor)
		VALUES($1,$2,$3,$4) RETURNING thread_seq`, v.Revision, v.Run, kind, actor).Scan(&seq); err != nil {
		return err
	}
	goal := v.Spec.Goal
	if goal == "" {
		goal = v.Spec.Title
	}
	content := fmt.Appendf(nil, `# %s

- Discussion %s · event %d
- Plan revision %d · SHA-256 %s
- Issue %d · Run %d · Attempt %s
- Delivery SHA-256 %s
- Decision recorded by %s

## Approved goal

    %q

## Decision and evidence

%s`, heading, domain.Thread, seq, v.Revision, digest, v.Issue, v.Run, v.Attempt, v.OutputHash, actor, goal, decision)
	return saveCheckpoint(ctx, tx, seq, content)
}

// Use a fence longer than any literal run in the supplied text. In addition
// to making the source readable, this preserves the text bytes in the file.
func appendCheckpointText(content []byte, title, body string) []byte {
	longest, run := 2, 0
	for i := 0; i < len(body); i++ {
		if body[i] == '~' {
			run++
			longest = max(longest, run)
		} else {
			run = 0
		}
	}
	fence := strings.Repeat("~", longest+1)
	return fmt.Appendf(content, "\n## %s\n\n%s\n%s\n%s\n", title, fence, body, fence)
}

func saveCheckpoint(ctx context.Context, tx pgx.Tx, seq int64, content []byte) error {
	_, err := tx.Exec(ctx, `INSERT INTO bean_checkpoints(event_seq,content,digest) VALUES($1,$2,$3)`, seq, content, domain.Hash(content))
	return err
}

func checkpoint(ctx context.Context, q queryer, seq int64) (domain.Checkpoint, error) {
	var receipt domain.Checkpoint
	err := q.QueryRow(ctx, `SELECT c.event_seq,e.kind,e.revision,c.digest,c.state,c.actual_path,c.problem
		FROM bean_checkpoints c JOIN bean_events e ON e.thread_seq=c.event_seq WHERE c.event_seq=$1`, seq).
		Scan(&receipt.Seq, &receipt.Kind, &receipt.Revision, &receipt.Digest, &receipt.State, &receipt.Path, &receipt.Problem)
	if errors.Is(err, pgx.ErrNoRows) {
		err = domain.Missing
	}
	return receipt, err
}

func (s *Store) Checkpoint(ctx context.Context, seq int64) (domain.Checkpoint, error) {
	var receipt domain.Checkpoint
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead}, func(tx pgx.Tx) error {
		if err := checkMainFence(ctx, tx); err != nil {
			return err
		}
		var err error
		receipt, err = checkpoint(ctx, tx, seq)
		return err
	})
	return receipt, err
}

func (s *Store) RetryCheckpoint(ctx context.Context, actor string, seq int64) (domain.Checkpoint, error) {
	if actor != "owner" {
		return domain.Checkpoint{}, domain.Denied
	}
	var receipt domain.Checkpoint
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE bean_checkpoints SET state='pending',problem='',retry_at=now()
			WHERE event_seq=$1 AND state='conflict'`, seq); err != nil {
			return err
		}
		var err error
		receipt, err = checkpoint(ctx, tx, seq)
		return err
	})
	return receipt, err
}

// writeCheckpoints processes one bounded batch for the bound host.
func (s *Store) writeCheckpoints(ctx context.Context, host *project.Host) error {
	for range 16 {
		var found bool
		err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
			var seq int64
			var content []byte
			var digest string
			err := tx.QueryRow(ctx, `SELECT c.event_seq,c.content,c.digest
				FROM bean_checkpoints c JOIN bean_thread t ON t.id=$1 AND t.bound_root=$2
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

			path, state, problem := publishCheckpoint(host, seq, content, digest)
			_, err = tx.Exec(ctx, `UPDATE bean_checkpoints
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

func publishCheckpoint(host *project.Host, seq int64, content []byte, digest string) (path, state, problem string) {
	if domain.Hash(content) != digest {
		return "", "conflict", "invalid_checkpoint_digest"
	}
	if len(content) > domain.MaxCheckpoint {
		return "", "conflict", "invalid_checkpoint_content"
	}
	base := fmt.Sprintf("%s/%019d", checkpointDir, seq)
	for _, path := range []string{base + ".md", base + "-aw-" + digest + ".md"} {
		err := host.PublishCheckpoint(path, content)
		if err == nil {
			return path, "written", ""
		}
		if !errors.Is(err, domain.Pending) {
			return "", "pending", "write_unavailable"
		}
	}
	return "", "conflict", "file_conflict"
}

// RunCheckpointWriter retries durable work on startup and while bound.
func (s *Store) RunCheckpointWriter(ctx context.Context, host *project.Host) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for ctx.Err() == nil {
		// Recover from an unavailable database on a later tick. Filesystem
		// failures are recorded on the pending receipt for inspection.
		_ = s.writeCheckpoints(ctx, host)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
