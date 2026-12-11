package postgres

import (
	"context"
	"errors"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/project"
	"github.com/jackc/pgx/v5"
)

func (s *Store) ExportProjectMarkdown(ctx context.Context, actor string, host *project.Host, selected domain.ProjectMarkdownReceipt, span *domain.ProjectMarkdownSpan) (domain.ProjectMarkdownExport, error) {
	root, err := markdownRoot(actor, host)
	if err != nil {
		return domain.ProjectMarkdownExport{}, err
	}
	var result domain.ProjectMarkdownExport
	err = pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead}, func(tx pgx.Tx) error {
		doc, err := readProjectMarkdown(ctx, tx, root, selected)
		if err != nil {
			return err
		}
		var projectID string
		if err := tx.QueryRow(ctx, `SELECT markdown_project_id::text FROM bean_thread WHERE id=$1 AND bound_root=$2`, domain.Thread, root).Scan(&projectID); err != nil {
			return err
		}
		result, err = domain.ExportProjectMarkdown(projectID, doc, span)
		return err
	})
	if err != nil {
		return domain.ProjectMarkdownExport{}, err
	}
	return result, nil
}

func (s *Store) ImportProjectMarkdown(ctx context.Context, actor string, host *project.Host, alias string, req domain.ProjectMarkdownImport) (domain.ImportedProjectMarkdown, error) {
	root, err := markdownRoot(actor, host)
	if err != nil {
		return domain.ImportedProjectMarkdown{}, err
	}
	save, err := req.Save(alias)
	if err != nil {
		return domain.ImportedProjectMarkdown{}, err
	}
	result := domain.ImportedProjectMarkdown{Origin: req.Export.Origin, ExportDigest: req.Export.Digest}
	err = pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		projectID, err := lockProjectMarkdown(ctx, tx, root)
		if err != nil {
			return err
		}
		if projectID == result.Origin.ProjectID {
			return domain.Denied
		}
		if err := checkProjectMarkdownVersion(ctx, tx, alias, *save.Expected); err != nil {
			return err
		}
		result.ProjectMarkdownReceipt, err = insertProjectMarkdown(ctx, tx, alias, save)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO bean_project_markdown_imports(alias,version,origin,export_digest) VALUES ($1,$2,$3,$4)`,
			result.Alias, result.Version, result.Origin, result.ExportDigest)
		return err
	})
	if err != nil {
		return domain.ImportedProjectMarkdown{}, err
	}
	return result, nil
}

func (s *Store) ProjectMarkdownImportOrigin(ctx context.Context, actor string, host *project.Host, selected domain.ProjectMarkdownReceipt) (domain.ImportedProjectMarkdown, error) {
	if actor != "owner" && actor != "main" {
		return domain.ImportedProjectMarkdown{}, domain.Denied
	}
	root, err := projectMarkdownRoot(host)
	if err != nil {
		return domain.ImportedProjectMarkdown{}, err
	}
	if err = selected.Validate(); err != nil {
		return domain.ImportedProjectMarkdown{}, err
	}
	result := domain.ImportedProjectMarkdown{ProjectMarkdownReceipt: selected}
	err = pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead}, func(tx pgx.Tx) error {
		if err := checkMainFence(ctx, tx); err != nil {
			return err
		}
		if err := checkProjectMarkdownBinding(ctx, tx, root); err != nil {
			return err
		}
		if actor == "main" {
			if err := checkSharedProjectMarkdownOrigin(ctx, tx, selected); err != nil {
				return err
			}
		}
		return tx.QueryRow(ctx, `SELECT i.origin,i.export_digest FROM bean_project_markdown_imports i
			JOIN bean_project_markdown m USING (alias,version) WHERE m.alias=$1 AND m.version=$2 AND m.digest=$3`,
			selected.Alias, selected.Version, selected.Digest).Scan(&result.Origin, &result.ExportDigest)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.ImportedProjectMarkdown{}, domain.Missing
	}
	if err != nil {
		return domain.ImportedProjectMarkdown{}, err
	}
	if result.Validate() != nil {
		return domain.ImportedProjectMarkdown{}, domain.BadArtifact
	}
	return result, nil
}

func checkSharedProjectMarkdownOrigin(ctx context.Context, tx pgx.Tx, selected domain.ProjectMarkdownReceipt) error {
	if err := checkSharedProjectMarkdown(ctx, tx, selected); !errors.Is(err, domain.Denied) {
		return err
	}
	// A pair shares this receipt's provenance. The library and single-note
	// draft continue to use the single-note share predicate.
	var shared bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM bean_context_specs WHERE approved_by='owner'
		AND knowledge_manifest->'entries' @> jsonb_build_array(jsonb_build_object('alias',$1::text,'version',$2::integer,'sha256',$3::text)))`,
		selected.Alias, selected.Version, selected.Digest).Scan(&shared); err != nil {
		return err
	}
	if !shared {
		return domain.Denied
	}
	return nil
}
