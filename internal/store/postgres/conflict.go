package postgres

import (
	"context"
	"errors"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

func (s *Store) recordConflict(ctx context.Context, tx pgx.Tx, v record, current []byte) error {
	if v.Spec.Operation != domain.FirstLine || v.Spec.Path != domain.Report {
		return nil
	}
	_, err := tx.Exec(ctx, `INSERT INTO bean_conflicts
		(issue_id,run_id,attempt_id,current_digest,path,base_digest,candidate_digest,base_bytes,current_bytes,candidate_bytes)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)
		ON CONFLICT (run_id,attempt_id,current_digest) DO NOTHING`,
		v.Issue, v.Run, v.Attempt, domain.Hash(current), v.Spec.Path, v.InputHash, v.OutputHash, v.Input, current, v.Candidate)
	return err
}

func (s *Store) Conflicts(ctx context.Context, run int) ([]domain.ConflictSummary, error) {
	rows, err := s.Pool.Query(ctx, `SELECT issue_id,run_id,attempt_id,current_digest,path,base_digest,candidate_digest
		FROM bean_conflicts WHERE run_id=$1 ORDER BY attempt_id,current_digest`, run)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []domain.ConflictSummary{}
	for rows.Next() {
		var v domain.ConflictSummary
		if err = rows.Scan(&v.Issue, &v.Run, &v.Attempt, &v.CurrentDigest, &v.Path, &v.BaseDigest, &v.CandidateDigest); err != nil {
			return nil, err
		}
		v.Thread = domain.Thread
		out = append(out, v)
	}
	return out, rows.Err()
}

func (s *Store) Conflict(ctx context.Context, run int, attempt, sha string) (domain.ConflictSnapshot, error) {
	var v domain.ConflictSnapshot
	err := s.Pool.QueryRow(ctx, `SELECT issue_id,run_id,attempt_id,current_digest,path,base_digest,candidate_digest,base_bytes,current_bytes,candidate_bytes
		FROM bean_conflicts WHERE run_id=$1 AND attempt_id=$2 AND current_digest=$3`, run, attempt, sha).
		Scan(&v.Issue, &v.Run, &v.Attempt, &v.CurrentDigest, &v.Path, &v.BaseDigest, &v.CandidateDigest, &v.Base, &v.Current, &v.Candidate)
	if errors.Is(err, pgx.ErrNoRows) {
		return v, domain.Missing
	}
	v.Thread = domain.Thread
	return v, err
}
