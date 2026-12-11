package postgres

import (
	"context"
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

func validReviewText(s string) bool {
	if len(s) > 2000 || strings.TrimSpace(s) == "" || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if r == 0 {
			return false
		}
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return false
		}
	}
	return true
}

func validVerdict(s string) bool {
	return s == "approved" || s == "changes_requested"
}

func (s *Store) ReviewInput(ctx context.Context, actor string, run int, attempt, digest string) (domain.ReviewInput, error) {
	if actor != "owner" {
		return domain.ReviewInput{}, domain.Denied
	}
	if !domain.ValidRequestKey(attempt) || !domain.ValidDigest(digest) {
		return domain.ReviewInput{}, domain.Invalid
	}
	v, err := lookup(ctx, s.Pool, run)
	if err != nil {
		return domain.ReviewInput{}, err
	}
	if v.Spec.Reviewer != actor || v.Spec.Acceptor == actor {
		return domain.ReviewInput{}, domain.Denied
	}
	if v.Run != run || v.Attempt != attempt || v.OutputHash != digest {
		return domain.ReviewInput{}, domain.Stale
	}
	if v.RunState != "succeeded" || domain.Hash(v.Candidate) != digest {
		return domain.ReviewInput{}, domain.Stale
	}
	return domain.ReviewInput{
		Run:       v.Run,
		Attempt:   v.Attempt,
		Digest:    digest,
		Goal:      v.Spec.Goal,
		Suite:     v.Spec.Suite,
		Candidate: append([]byte(nil), v.Candidate...),
	}, nil
}

func (s *Store) Review(ctx context.Context, actor string, run int, in domain.Review) (domain.Review, error) {
	if actor != "owner" {
		return domain.Review{}, domain.Denied
	}
	if in.Run != run || !domain.ValidRequestKey(in.Attempt) || !domain.ValidDigest(in.Digest) || !validVerdict(in.Verdict) {
		return domain.Review{}, domain.Invalid
	}
	in.Reason = strings.TrimSpace(in.Reason)
	in.Evidence = strings.TrimSpace(in.Evidence)
	if !validReviewText(in.Reason) || !validReviewText(in.Evidence) {
		return domain.Review{}, domain.Invalid
	}

	v, err := s.change(ctx, run, func(tx pgx.Tx, v record) error {
		if v.Spec.Reviewer != actor || v.Spec.Acceptor == actor {
			return domain.Denied
		}

		var reviewer, verdict, reason, evidence string
		err := tx.QueryRow(ctx, `SELECT reviewer,verdict,reason,evidence
			FROM bean_reviews
			WHERE run_id=$1 AND attempt_id=$2 AND candidate_digest=$3`,
			run, in.Attempt, in.Digest,
		).Scan(&reviewer, &verdict, &reason, &evidence)
		switch {
		case err == nil:
			if reviewer == actor && verdict == in.Verdict && reason == in.Reason && evidence == in.Evidence {
				return nil
			}
			return domain.KeyConflict
		case !errors.Is(err, pgx.ErrNoRows):
			return err
		}

		if !v.active {
			return domain.Unapproved
		}
		if v.Run != run || v.Attempt != in.Attempt || v.OutputHash != in.Digest {
			return domain.Stale
		}
		if v.RunState != "succeeded" || v.IssueState != "awaiting_acceptance" {
			return domain.WrongState
		}
		if domain.Hash(v.Candidate) != in.Digest {
			return domain.Stale
		}

		if _, err = tx.Exec(ctx, `INSERT INTO bean_reviews(run_id,attempt_id,candidate_digest,reviewer,verdict,reason,evidence)
			VALUES($1,$2,$3,$4,$5,$6,$7)`,
			run, in.Attempt, in.Digest, actor, in.Verdict, in.Reason, in.Evidence,
		); err != nil {
			return err
		}
		if in.Verdict == "changes_requested" {
			return recordDeliveryCheckpoint(ctx, tx, v, actor, &in)
		}
		return event(ctx, tx, v.Revision, v.Run, "review."+in.Verdict, actor)
	})
	if err != nil {
		return domain.Review{}, err
	}

	return domain.Review{
		Run:      v.Run,
		Attempt:  in.Attempt,
		Digest:   in.Digest,
		Verdict:  in.Verdict,
		Reason:   in.Reason,
		Evidence: in.Evidence,
	}, nil
}

func (s *Store) ReviewStatus(ctx context.Context, run int) (domain.Review, error) {
	var out domain.Review
	err := s.Pool.QueryRow(ctx, `SELECT rv.run_id,rv.attempt_id,rv.candidate_digest,rv.verdict,rv.reason,rv.evidence
        FROM bean_reviews rv JOIN bean_runs r ON r.id=rv.run_id AND r.attempt_id=rv.attempt_id AND r.candidate_digest=rv.candidate_digest
        WHERE rv.run_id=$1`, run).Scan(
		&out.Run, &out.Attempt, &out.Digest, &out.Verdict, &out.Reason, &out.Evidence,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Review{}, domain.Missing
	}
	return out, err
}

func requireReview(ctx context.Context, tx pgx.Tx, v record) error {
	if v.Spec.Reviewer == "" {
		return nil
	}
	var ok bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(
		SELECT 1
		FROM bean_reviews
		WHERE run_id=$1
		  AND attempt_id=$2
		  AND candidate_digest=$3
		  AND reviewer=$4
		  AND verdict='approved'
	)`, v.Run, v.Attempt, v.OutputHash, v.Spec.Reviewer).Scan(&ok)
	if err != nil {
		return err
	}
	if !ok {
		return domain.ReviewRequired
	}
	return nil
}
