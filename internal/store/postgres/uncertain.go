package postgres

import (
	"context"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

// Lost records an observation. It does not establish that a worker stopped.
func (s *Store) Lost(ctx context.Context, id int, attempt, actor string) (domain.Delivery, error) {
	if actor != "main" && actor != "owner" {
		return domain.Delivery{}, domain.Denied
	}
	if !domain.ValidRequestKey(attempt) {
		return domain.Delivery{}, domain.Invalid
	}
	v, err := s.change(ctx, id, func(tx pgx.Tx, v record) error {
		if v.Attempt != attempt {
			return domain.WrongAttempt
		}
		if v.RunState == "needs_check" {
			return nil
		}
		if v.RunState != "running" {
			return domain.WrongState
		}
		if _, err := tx.Exec(ctx, "UPDATE bean_runs SET state='needs_check' WHERE id=$1", id); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "INSERT INTO bean_events(revision,run_id,kind,actor,detail) VALUES($1,$2,'needs_check',$3,$4)", v.Revision, id, actor, attempt)
		return err
	})
	return v.Delivery, err
}
