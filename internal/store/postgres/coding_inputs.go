package postgres

import (
	"context"
	"errors"

	"github.com/16deng/bean-agent/internal/coding"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/inputbundle"
	"github.com/jackc/pgx/v5"
)

// ClaimedCodingInputs checks the same authority for both views. The manifest
// needs only the frozen digests and can be read without loading the source.
func (s *Store) ClaimedCodingInputs(ctx context.Context, run int, attempt string, includeSource bool) (inputbundle.CodingManifest, []byte, error) {
	if !domain.ValidRequestKey(attempt) {
		return inputbundle.CodingManifest{}, nil, domain.Invalid
	}
	var sourceHash, suiteHash string
	var source []byte
	err := s.Pool.QueryRow(ctx, `SELECT r.input_digest, p.suite_digest, CASE WHEN $6 THEN r.input_body END
		FROM bean_runs r JOIN bean_context_specs p ON p.revision=r.revision
		JOIN bean_thread t ON t.active=p.revision AND t.id=$3
		WHERE r.id=$1 AND r.attempt_id=$2 AND r.state='preparing' AND p.approved_by='owner'
		AND p.approved_at IS NOT NULL AND p.operation=$4 AND p.source_path=$5`,
		run, attempt, domain.Thread, coding.Operation, coding.Path, includeSource).Scan(&sourceHash, &suiteHash, &source)
	if errors.Is(err, pgx.ErrNoRows) {
		return inputbundle.CodingManifest{}, nil, domain.Missing
	}
	if err != nil {
		return inputbundle.CodingManifest{}, nil, err
	}
	if !domain.ValidDigest(sourceHash) || !domain.ValidDigest(suiteHash) {
		return inputbundle.CodingManifest{}, nil, domain.BadArtifact
	}
	manifest := inputbundle.CodingManifest{
		Run: run, Attempt: attempt,
		Files: [2]inputbundle.CodingFileRef{
			{Path: coding.Path, SHA256: sourceHash},
			{Path: inputbundle.CodingSuitePath, SHA256: suiteHash},
		},
	}
	return manifest, source, nil
}
