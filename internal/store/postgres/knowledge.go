package postgres

import (
	"context"
	"errors"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

func (s *Store) Knowledge(ctx context.Context, run int, attempt, hash string) (v domain.KnowledgeRead, err error) {
	if !domain.ValidRequestKey(attempt) || !domain.ValidDigest(hash) {
		return v, domain.Invalid
	}
	err = s.Pool.QueryRow(ctx, `SELECT r.id,r.attempt_id,p.knowledge_digest,p.knowledge_text
		FROM bean_runs r JOIN bean_review_specs p ON p.revision=r.revision
		JOIN bean_thread t ON t.active=p.revision
		WHERE r.id=$1 AND r.attempt_id=$2 AND r.state IN ('running', 'retry_running')
		AND p.knowledge_digest=$3 AND p.approved_by='owner'`,
		run, attempt, hash).Scan(&v.Run, &v.Attempt, &v.Hash, &v.Text)
	if errors.Is(err, pgx.ErrNoRows) {
		return v, domain.Missing
	}
	return v, err
}
