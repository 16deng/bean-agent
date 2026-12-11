package postgres

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/project"
	"github.com/jackc/pgx/v5"
)

func (s *Store) Rework(ctx context.Context, actor string, id int, attempt, digest string, host *project.Host) (domain.Delivery, error) {
	var out domain.Delivery
	if actor != "main" {
		return out, domain.Denied
	}
	if !domain.ValidRequestKey(attempt) || !domain.ValidDigest(digest) {
		return out, domain.Invalid
	}

	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := lockThread(ctx, tx); err != nil {
			return err
		}

		var oldAttempt, oldDigest string
		var raw []byte
		err := tx.QueryRow(ctx, `SELECT old_attempt,old_digest,receipt
			FROM bean_review_predecessors
			WHERE old_run=$1`, id).Scan(&oldAttempt, &oldDigest, &raw)
		switch {
		case err == nil:
			if oldAttempt != attempt || oldDigest != digest {
				return domain.Stale
			}
			return json.Unmarshal(raw, &out)
		case !errors.Is(err, pgx.ErrNoRows):
			return err
		}

		prev, err := lookup(ctx, tx, id)
		if err != nil {
			return err
		}
		if !prev.active {
			return domain.Unapproved
		}
		if prev.Spec.Reviewer != "owner" || prev.Spec.Acceptor == prev.Spec.Reviewer {
			return domain.WrongState
		}
		if prev.Run != id || prev.Attempt != attempt || prev.OutputHash != digest {
			return domain.Stale
		}
		if prev.RunState != "succeeded" || prev.IssueState != "awaiting_acceptance" {
			return domain.WrongState
		}
		if prev.AcceptedBy != "" || prev.AcceptedHash != "" {
			return domain.WrongState
		}
		if domain.Hash(prev.Input) != prev.InputHash || domain.Hash(prev.Candidate) != digest {
			return domain.Stale
		}

		var verdict string
		err = tx.QueryRow(ctx, `SELECT verdict
			FROM bean_reviews
			WHERE run_id=$1
			  AND attempt_id=$2
			  AND candidate_digest=$3
			  AND reviewer=$4`,
			prev.Run, attempt, digest, prev.Spec.Reviewer,
		).Scan(&verdict)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return domain.WrongState
		case err != nil:
			return err
		case verdict != "changes_requested":
			return domain.WrongState
		}

		// Moving the Issue prevents the predecessor from publishing again.
		// Verify the actual bytes before making that transition, not on replay.
		path := domain.CodingFile(prev.Run)
		if host == nil || prev.WriteState != "written" || prev.ActualPath != path {
			return domain.Pending
		}
		actual, err := host.Read(path)
		if err != nil || !bytes.Equal(actual, prev.Candidate) || domain.Hash(actual) != digest {
			return domain.Pending
		}

		var next int
		if err = tx.QueryRow(ctx, `INSERT INTO bean_runs(revision,input_body,input_digest)
			VALUES($1,$2,$3)
			RETURNING id`,
			prev.Revision, prev.Input, prev.InputHash,
		).Scan(&next); err != nil {
			return err
		}

		if _, err = tx.Exec(ctx, `INSERT INTO bean_review_predecessors(
			old_run,next_run,issue_id,old_attempt,old_digest,write_state,candidate_path,actual_path,receipt
		) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)`,
			prev.Run, next, prev.Issue, prev.Attempt, digest, prev.WriteState, prev.CandidatePath, prev.ActualPath, []byte(`{}`),
		); err != nil {
			return err
		}

		tag, err := tx.Exec(ctx, `UPDATE bean_issues
			SET run_id=$1,state='open',write_state='pending',actual_path='',candidate_path='',accepted_by=NULL,accepted_digest=NULL
			WHERE id=$2 AND run_id=$3`,
			next, prev.Issue, prev.Run,
		)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return domain.Stale
		}

		now, err := lookup(ctx, tx, next)
		if err != nil {
			return err
		}
		out = now.Delivery

		raw, err = json.Marshal(out)
		if err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `UPDATE bean_review_predecessors
			SET receipt=$2
			WHERE old_run=$1`,
			prev.Run, raw,
		); err != nil {
			return err
		}

		return event(ctx, tx, prev.Revision, next, "queued", actor)
	})
	return out, err
}

func (s *Store) ReviewVersions(ctx context.Context, id int) (domain.VersionHistory, error) {
	h := domain.VersionHistory{Thread: domain.Thread}
	// Resolve the originating Issue and every version in one statement so a
	// concurrent rework never leaves the reader between two assignments.
	rows, err := s.Pool.Query(ctx, `SELECT i.id,r.id,coalesce(r.attempt_id,''),coalesce(r.candidate_digest,''),i.state,coalesce(rv.verdict,''),coalesce(rv.reason,'')
  FROM bean_delivery_issues original JOIN bean_delivery_issues i ON i.id=original.id
  JOIN bean_runs r ON r.id=i.run_id JOIN bean_context_specs p ON p.revision=r.revision
  LEFT JOIN bean_reviews rv ON rv.run_id=r.id AND rv.attempt_id=r.attempt_id AND rv.candidate_digest=r.candidate_digest
  WHERE original.run_id=$1 AND p.reviewer<>'' ORDER BY r.id`, id)
	if err != nil {
		return h, err
	}
	defer rows.Close()
	for rows.Next() {
		var v domain.ReviewVersion
		if err = rows.Scan(&h.Issue, &v.Run, &v.Attempt, &v.Digest, &v.State, &v.Verdict, &v.Reason); err != nil {
			return h, err
		}
		h.Versions = append(h.Versions, v)
	}
	if err = rows.Err(); err != nil {
		return h, err
	}
	if len(h.Versions) == 0 {
		return h, domain.Missing
	}
	return h, nil
}
