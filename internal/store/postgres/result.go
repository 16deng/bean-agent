package postgres

import (
	"bytes"
	"context"
	"errors"

	"github.com/16deng/bean-agent/internal/coding"
	"github.com/16deng/bean-agent/internal/domain"
)

// Result returns a receipt only for bytes committed for this run and attempt.
// Grading and the delivered event remain in the original completion path.
func (s *Store) Result(ctx context.Context, id int, attempt, hash string, candidate []byte) (r domain.ResultReceipt, err error) {
	if !domain.ValidRequestKey(attempt) || !domain.ValidDigest(hash) {
		return r, domain.Invalid
	}
	if domain.Hash(candidate) != hash {
		return r, domain.BadArtifact
	}
	d, err := s.complete(ctx, id, candidate, attempt)
	if errors.Is(err, domain.WrongAttempt) {
		return r, s.retiredResult(ctx, id, attempt, hash, candidate)
	}
	state := "applied"
	if errors.Is(err, domain.WrongState) {
		// A first completion can win while another copy is being graded.
		v, e := lookup(ctx, s.Pool, id)
		if e != nil {
			return r, e
		}
		if v.Attempt != attempt {
			return r, s.retiredResult(ctx, id, attempt, hash, candidate)
		}
		if v.RunState != "succeeded" {
			return r, domain.WrongState
		}
		if v.OutputHash != hash || !bytes.Equal(v.Candidate, candidate) {
			return r, domain.BadArtifact
		}
		d, err, state = v.Delivery, nil, "already_applied"
	}
	if err != nil {
		return r, err
	}
	return domain.ResultReceipt{Run: d.Run, Attempt: d.Attempt, Hash: d.OutputHash, State: state}, nil
}

// Only an explicitly retired attempt for this Run can add a historical version.
// A duplicate does not change the bytes or the original recording time.
func (s *Store) retiredResult(ctx context.Context, id int, attempt, hash string, candidate []byte) error {
	if len(candidate) > domain.MaxReport || !coding.Safe(candidate) {
		return domain.WrongAttempt
	}
	var retired bool
	err := s.Pool.QueryRow(ctx, `WITH retired AS (
		SELECT run_id,previous_attempt FROM bean_retry_checks WHERE run_id=$1 AND previous_attempt=$2
	), saved AS (
		INSERT INTO bean_late_results(run_id,attempt_id,digest,source)
		SELECT run_id,previous_attempt,$3,$4 FROM retired ON CONFLICT DO NOTHING
	) SELECT EXISTS(SELECT FROM retired)`, id, attempt, hash, candidate).Scan(&retired)
	if err != nil {
		return err
	}
	if retired {
		return domain.LateArchived
	}
	return domain.WrongAttempt
}
