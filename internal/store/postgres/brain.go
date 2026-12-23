package postgres

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

func scanBrainRow(row pgx.Row, projectID string) (domain.BrainSyncView, error) {
	var view domain.BrainSyncView
	var raw []byte
	if err := row.Scan(&view.ProjectID, &view.ProjectSlug, &view.Revision, &view.UpdatedAt, &raw); err != nil {
		return view, err
	}
	view.UpdatedAt = view.UpdatedAt.UTC()
	snapshot, err := decodeBrainPayload(raw)
	if err != nil || view.ProjectID != projectID {
		return domain.BrainSyncView{}, domain.BadArtifact
	}
	view.Payload = snapshot
	if err := view.Validate(projectID); err != nil {
		return domain.BrainSyncView{}, domain.BadArtifact
	}
	return view, nil
}

func decodeBrainPayload(raw []byte) (domain.BrainSnapshot, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var snapshot domain.BrainSnapshot
	if err := dec.Decode(&snapshot); err != nil {
		return domain.BrainSnapshot{}, domain.BadArtifact
	}
	if err := snapshot.Validate(); err != nil {
		return domain.BrainSnapshot{}, domain.BadArtifact
	}
	return snapshot, nil
}

// GetBrain returns the stored central Brain snapshot for one project, or
// domain.Missing when no snapshot has been pushed yet.
func (s *Store) GetBrain(ctx context.Context, projectID string) (domain.BrainSyncView, error) {
	if !domain.ValidProjectID(projectID) {
		return domain.BrainSyncView{}, domain.Invalid
	}
	view, err := scanBrainRow(s.Pool.QueryRow(ctx, `SELECT project_id, project_slug, revision, updated_at, payload
		FROM bean_v2_brain WHERE project_id=$1`, projectID), projectID)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.BrainSyncView{}, domain.Missing
	}
	if err != nil {
		return domain.BrainSyncView{}, err
	}
	return view, nil
}

// PutBrain stores one snapshot using an optimistic revision check. expected
// revision 0 creates the first snapshot. A mismatch never overwrites stored
// data and returns *domain.BrainSyncConflict with the current remote snapshot.
func (s *Store) PutBrain(ctx context.Context, actor, projectID string, expectedRevision int, write domain.BrainSyncWrite) (domain.BrainSyncView, error) {
	if actor != "owner" {
		return domain.BrainSyncView{}, domain.Denied
	}
	if !domain.ValidProjectID(projectID) || expectedRevision < 0 || expectedRevision > math.MaxInt32 || write.Validate() != nil {
		return domain.BrainSyncView{}, domain.Invalid
	}
	raw, err := json.Marshal(write.Payload)
	if err != nil || len(raw) > domain.MaxBrainSyncPayloadBytes {
		return domain.BrainSyncView{}, domain.Invalid
	}
	var saved domain.BrainSyncView
	var conflict *domain.BrainSyncView
	err = pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		var exists int
		if err := tx.QueryRow(ctx, `SELECT 1 FROM bean_projects WHERE project_id=$1`, projectID).Scan(&exists); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return domain.Missing
			}
			return err
		}
		var row pgx.Row
		if expectedRevision == 0 {
			row = tx.QueryRow(ctx, `INSERT INTO bean_v2_brain (project_id, project_slug, revision, payload)
				VALUES ($1, $2, 1, $3::jsonb)
				ON CONFLICT (project_id) DO NOTHING
				RETURNING project_id, project_slug, revision, updated_at, payload`,
				projectID, write.ProjectSlug, string(raw))
		} else {
			row = tx.QueryRow(ctx, `UPDATE bean_v2_brain SET project_slug=$2, revision=revision+1, payload=$3::jsonb,
				updated_at=clock_timestamp()
				WHERE project_id=$1 AND revision=$4
				RETURNING project_id, project_slug, revision, updated_at, payload`,
				projectID, write.ProjectSlug, string(raw), expectedRevision)
		}
		saved, err = scanBrainRow(row, projectID)
		if err == nil {
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		current, currentErr := scanBrainRow(tx.QueryRow(ctx, `SELECT project_id, project_slug, revision, updated_at, payload
			FROM bean_v2_brain WHERE project_id=$1`, projectID), projectID)
		if errors.Is(currentErr, pgx.ErrNoRows) {
			return domain.Missing
		}
		if currentErr != nil {
			return currentErr
		}
		conflict = &current
		return nil
	})
	if err != nil {
		return domain.BrainSyncView{}, err
	}
	if conflict != nil {
		return domain.BrainSyncView{}, &domain.BrainSyncConflict{Current: *conflict}
	}
	return saved, nil
}
