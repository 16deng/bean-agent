package postgres

import (
	"bytes"
	"context"
	"errors"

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
	state := "applied"
	if errors.Is(err, domain.WrongState) {
		// A first completion can win while another copy is being graded.
		v, e := lookup(ctx, s.Pool, id)
		if e != nil {
			return r, e
		}
		if v.Attempt != attempt {
			return r, domain.WrongAttempt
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
