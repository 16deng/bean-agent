package postgres

import (
	"context"
	"errors"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

func (s *Store) ArchivedVersions(ctx context.Context, run int, attempt, after string) (domain.ArchivePage, error) {
	if run <= 0 || !domain.ValidRequestKey(attempt) || (after != "" && !domain.ValidDigest(after)) {
		return domain.ArchivePage{}, domain.Invalid
	}

	// Starting from the retry check distinguishes a missing attempt from an empty page.
	var hashes []string
	err := s.Pool.QueryRow(ctx, `SELECT ARRAY(
		SELECT l.digest
		FROM bean_late_results AS l
		WHERE l.run_id = r.run_id AND l.attempt_id = r.previous_attempt
			AND ($3::text = '' OR l.digest COLLATE "C" > $3::text COLLATE "C")
		ORDER BY l.digest COLLATE "C"
		LIMIT $4
	)
	FROM bean_retry_checks AS r
	WHERE r.run_id = $1 AND r.previous_attempt = $2`, run, attempt, after, domain.ArchivePageSize+1).Scan(&hashes)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.ArchivePage{}, domain.Missing
	}
	if err != nil {
		return domain.ArchivePage{}, err
	}
	for _, hash := range hashes {
		if !domain.ValidDigest(hash) {
			return domain.ArchivePage{}, domain.BadArtifact
		}
	}
	if hashes == nil {
		hashes = []string{}
	}
	page := domain.ArchivePage{Run: run, Attempt: attempt, Hashes: hashes}
	if len(hashes) > domain.ArchivePageSize {
		page.Hashes = hashes[:domain.ArchivePageSize:domain.ArchivePageSize]
		page.Next = page.Hashes[len(page.Hashes)-1]
	}
	return page, nil
}
