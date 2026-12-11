package postgres

import (
	"context"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

// PendingDesk reads the current authority and its published deliveries from one snapshot.
func (s *Store) PendingDesk(ctx context.Context, actor string) (domain.PendingDesk, error) {
	out := domain.PendingDesk{Thread: domain.Thread, Pending: []domain.PendingDeskEntry{}}
	if actor != "owner" && actor != "main" {
		return out, domain.Denied
	}
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var active *int
		if err := tx.QueryRow(ctx, "SELECT active FROM bean_thread WHERE id=$1", domain.Thread).Scan(&active); err != nil || active == nil {
			return err
		}
		plan, err := readPlan(ctx, tx, *active)
		if err != nil || plan.Spec.Acceptor != actor {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT i.id,r.id,r.revision,r.candidate_digest,i.actual_path
FROM bean_issues i
JOIN bean_runs r ON r.id=i.run_id
WHERE r.revision=$1
  AND i.state='awaiting_acceptance'
  AND r.state IN ('succeeded','retry_succeeded')
  AND r.candidate_digest IS NOT NULL
  AND i.actual_path<>''
  AND ($2='' OR EXISTS (
      SELECT 1 FROM bean_reviews rv
      WHERE rv.run_id=r.id
        AND rv.attempt_id=r.attempt_id
        AND rv.candidate_digest=r.candidate_digest
        AND rv.reviewer=$2
        AND rv.verdict='approved'
  ))
ORDER BY i.id,r.id`, plan.Revision, plan.Spec.Reviewer)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var item domain.PendingDeskEntry
			if err := rows.Scan(&item.IssueID, &item.RunID, &item.Revision, &item.CandidateSHA256, &item.ActualPath); err != nil {
				return err
			}
			out.Pending = append(out.Pending, item)
		}
		return rows.Err()
	})
	return out, err
}
