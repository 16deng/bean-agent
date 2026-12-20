package postgres

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

func (s *Store) PublishWorkflowNote(ctx context.Context, actor, projectID, alias string, save domain.ProjectMarkdownSave) (domain.ProjectMarkdownReceipt, error) {
	if actor != "owner" {
		return domain.ProjectMarkdownReceipt{}, domain.Denied
	}
	// PostgreSQL text cannot preserve an embedded NUL.
	if !domain.ValidProjectID(projectID) || save.Validate(alias) != nil || bytes.IndexByte(save.Content, 0) >= 0 {
		return domain.ProjectMarkdownReceipt{}, domain.Invalid
	}
	expected := *save.Expected
	receipt := domain.ProjectMarkdownReceipt{Alias: alias, Version: expected + 1, Digest: save.Digest}
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		if err := lockWorkflowProject(ctx, tx, projectID); err != nil {
			return err
		}
		var latest int
		if err := tx.QueryRow(ctx, `SELECT COALESCE(max(version), 0) FROM bean_v2_notes WHERE project_id=$1 AND alias=$2`,
			projectID, alias).Scan(&latest); err != nil {
			return err
		}
		if latest != expected {
			// A lost reply can be recovered even after subsequent publications.
			var replay bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM bean_v2_notes
				WHERE project_id=$1 AND alias=$2 AND version=$3 AND sha256=$4 AND content COLLATE "C"=$5
				AND created_by='owner' AND source_json='{}'::jsonb)`,
				projectID, alias, receipt.Version, receipt.Digest, string(save.Content)).Scan(&replay); err != nil {
				return err
			}
			if replay {
				return nil
			}
			return domain.Stale
		}
		_, err := tx.Exec(ctx, `INSERT INTO bean_v2_notes (project_id, alias, version, content, sha256, source_json, created_by)
			VALUES ($1, $2, $3, $4, $5, '{}', 'owner')`, projectID, alias, receipt.Version, string(save.Content), receipt.Digest)
		return err
	})
	if err != nil {
		return domain.ProjectMarkdownReceipt{}, err
	}
	return receipt, nil
}

func (s *Store) SearchWorkflowNotes(ctx context.Context, actor, projectID string, q domain.ProjectMarkdownSearch) (domain.ProjectMarkdownIndex, error) {
	if actor != "owner" && actor != "main" {
		return domain.ProjectMarkdownIndex{}, domain.Denied
	}
	if !domain.ValidProjectID(projectID) || q.Validate() != nil {
		return domain.ProjectMarkdownIndex{}, domain.Invalid
	}
	var page domain.ProjectMarkdownIndex
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if err := checkMainFence(ctx, tx); err != nil {
			return err
		}
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM bean_projects WHERE project_id=$1)`, projectID).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return domain.Missing
		}
		// Resolve the latest visible version first, even when an older version matches the search term.
		rows, err := tx.Query(ctx, `WITH visible AS MATERIALIZED (
			SELECT DISTINCT ON (n.alias COLLATE "C") n.alias, n.version, n.sha256, n.content
			FROM bean_v2_notes n
			WHERE n.project_id=$1 AND n.alias COLLATE "C" > $3::text
			AND ($2::text='owner' OR EXISTS (
				SELECT 1 FROM bean_v2_shared_notes sh
				WHERE sh.project_id=n.project_id AND sh.alias=n.alias AND sh.version=n.version AND sh.sha256=n.sha256
			))
			ORDER BY n.alias COLLATE "C", n.version DESC
		)
		SELECT alias, version, sha256 FROM visible
		WHERE $4::text='' OR strpos(alias, $4)>0 OR strpos(content, $4)>0
		ORDER BY alias COLLATE "C" LIMIT $5`, projectID, actor, q.After, q.Query, domain.ProjectMarkdownPageSize+1)
		if err != nil {
			return err
		}
		page.Entries, err = pgx.CollectRows(rows, pgx.RowToStructByPos[domain.ProjectMarkdownReceipt])
		return err
	})
	if err != nil {
		return domain.ProjectMarkdownIndex{}, err
	}
	if len(page.Entries) > domain.ProjectMarkdownPageSize {
		page.Entries = page.Entries[:domain.ProjectMarkdownPageSize]
		page.NextAfter = page.Entries[len(page.Entries)-1].Alias
	}
	return page, nil
}

func (s *Store) WorkflowNote(ctx context.Context, actor, projectID, alias string, version int) (domain.ProjectMarkdown, error) {
	if actor != "owner" {
		return domain.ProjectMarkdown{}, domain.Denied
	}
	if !domain.ValidProjectID(projectID) || !domain.ValidProjectMarkdownAlias(alias) || version < 1 || version > domain.MaxProjectMarkdownVersion {
		return domain.ProjectMarkdown{}, domain.Invalid
	}
	var note domain.ProjectMarkdown
	var content, author string
	err := s.Pool.QueryRow(ctx, `SELECT alias, version, sha256, content, created_by FROM bean_v2_notes
		WHERE project_id=$1 AND alias=$2 AND version=$3`, projectID, alias, version).
		Scan(&note.Alias, &note.Version, &note.Digest, &content, &author)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.ProjectMarkdown{}, domain.Missing
	}
	if err != nil {
		return domain.ProjectMarkdown{}, err
	}
	note.Content = []byte(content)
	if author != "owner" || note.Validate() != nil {
		return domain.ProjectMarkdown{}, domain.BadArtifact
	}
	return note, nil
}

// ImportWorkflowQBaseNote freezes an owner-selected qbase file or UTF-8 slice
// as a new private version in bean_v2_notes with sanitized provenance in source_json.
func (s *Store) ImportWorkflowQBaseNote(ctx context.Context, actor, projectID, alias string, req domain.WorkflowQBaseNoteImport) (domain.WorkflowNoteQBaseOrigin, error) {
	if actor != "owner" {
		return domain.WorkflowNoteQBaseOrigin{}, domain.Denied
	}
	if !domain.ValidProjectID(projectID) || req.Validate(alias) != nil {
		return domain.WorkflowNoteQBaseOrigin{}, domain.Invalid
	}
	sourceJSON, err := json.Marshal(req.Source)
	if err != nil {
		return domain.WorkflowNoteQBaseOrigin{}, domain.Invalid
	}
	expected := *req.Expected
	origin := domain.WorkflowNoteQBaseOrigin{
		ProjectMarkdownReceipt: domain.ProjectMarkdownReceipt{
			Alias:   alias,
			Version: expected + 1,
			Digest:  req.Digest,
		},
		Source: req.Source,
	}
	err = pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		if err := lockWorkflowProject(ctx, tx, projectID); err != nil {
			return err
		}
		var latest int
		if err := tx.QueryRow(ctx, `SELECT COALESCE(max(version), 0) FROM bean_v2_notes WHERE project_id=$1 AND alias=$2`,
			projectID, alias).Scan(&latest); err != nil {
			return err
		}
		if latest != expected {
			var replay bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM bean_v2_notes
				WHERE project_id=$1 AND alias=$2 AND version=$3 AND sha256=$4 AND content COLLATE "C"=$5
				AND created_by='owner' AND source_json=$6::jsonb)`,
				projectID, alias, origin.Version, origin.Digest, string(req.Content), string(sourceJSON)).Scan(&replay); err != nil {
				return err
			}
			if replay {
				return nil
			}
			return domain.Stale
		}
		_, err := tx.Exec(ctx, `INSERT INTO bean_v2_notes (project_id, alias, version, content, sha256, source_json, created_by)
			VALUES ($1, $2, $3, $4, $5, $6::jsonb, 'owner')`,
			projectID, alias, origin.Version, string(req.Content), origin.Digest, string(sourceJSON))
		return err
	})
	if err != nil {
		return domain.WorkflowNoteQBaseOrigin{}, err
	}
	return origin, nil
}

// WorkflowNoteQBaseSource reads sanitized qbase provenance for an exact V2 note version.
// Owner can inspect any version in the project; current main can only inspect versions
// already shared through an owner-approved plan.
func (s *Store) WorkflowNoteQBaseSource(ctx context.Context, actor, projectID, alias string, version int) (domain.WorkflowNoteQBaseOrigin, error) {
	if actor != "owner" && actor != "main" {
		return domain.WorkflowNoteQBaseOrigin{}, domain.Denied
	}
	if !domain.ValidProjectID(projectID) || !domain.ValidProjectMarkdownAlias(alias) || version < 1 || version > domain.MaxProjectMarkdownVersion {
		return domain.WorkflowNoteQBaseOrigin{}, domain.Invalid
	}
	var origin domain.WorkflowNoteQBaseOrigin
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if err := checkMainFence(ctx, tx); err != nil {
			return err
		}
		var content, author string
		var rawSource []byte
		var shared bool
		err := tx.QueryRow(ctx, `SELECT n.alias, n.version, n.sha256, n.content, n.created_by, n.source_json,
			EXISTS (
				SELECT 1 FROM bean_v2_shared_notes sh
				WHERE sh.project_id=n.project_id AND sh.alias=n.alias AND sh.version=n.version AND sh.sha256=n.sha256
			)
			FROM bean_v2_notes n
			WHERE n.project_id=$1 AND n.alias=$2 AND n.version=$3`,
			projectID, alias, version).
			Scan(&origin.Alias, &origin.Version, &origin.Digest, &content, &author, &rawSource, &shared)
		if errors.Is(err, pgx.ErrNoRows) {
			if actor == "main" {
				return domain.Denied
			}
			return domain.Missing
		}
		if err != nil {
			return err
		}
		if actor == "main" && !shared {
			return domain.Denied
		}
		if author != "owner" || domain.Hash([]byte(content)) != origin.Digest {
			return domain.BadArtifact
		}
		trimmed := bytes.TrimSpace(rawSource)
		if bytes.Equal(trimmed, []byte("{}")) {
			return domain.Missing
		}
		dec := json.NewDecoder(bytes.NewReader(trimmed))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&origin.Source); err != nil || dec.More() {
			return domain.BadArtifact
		}
		if origin.Validate() != nil || origin.Source.Validate([]byte(content)) != nil {
			return domain.BadArtifact
		}
		return nil
	})
	if err != nil {
		return domain.WorkflowNoteQBaseOrigin{}, err
	}
	return origin, nil
}
