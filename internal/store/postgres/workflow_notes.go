package postgres

import (
	"bytes"
	"context"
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
