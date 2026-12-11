package postgres

import (
	"context"
	"errors"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/project"
	"github.com/jackc/pgx/v5"
)

func markdownRoot(actor string, host *project.Host) (string, error) {
	if actor != "owner" {
		return "", domain.Denied
	}
	if host == nil || host.Identity() == "" {
		return "", domain.Unavailable
	}
	return host.Identity(), nil
}

func (s *Store) SaveProjectMarkdown(ctx context.Context, actor string, host *project.Host, alias string, req domain.ProjectMarkdownSave) (domain.ProjectMarkdownReceipt, error) {
	var receipt domain.ProjectMarkdownReceipt
	root, err := markdownRoot(actor, host)
	if err != nil {
		return receipt, err
	}
	if err = req.Validate(alias); err != nil {
		return receipt, err
	}
	err = pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		// Use the existing singleton ledger row as the transaction lock. The
		// next statement sees the winning insert after waiting for that lock.
		var id string
		err := tx.QueryRow(ctx, `SELECT id FROM bean_thread WHERE id=$1 AND bound_root=$2 FOR UPDATE`, domain.Thread, root).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.Denied
		}
		if err != nil {
			return err
		}
		var current int
		if err = tx.QueryRow(ctx, `SELECT COALESCE(max(version),0) FROM bean_project_markdown WHERE alias=$1`, alias).Scan(&current); err != nil {
			return err
		}
		if current != *req.Expected {
			return domain.Stale
		}
		return tx.QueryRow(ctx, `INSERT INTO bean_project_markdown(alias,version,digest,content,author)
			VALUES($1,$2,$3,$4,$5) RETURNING alias,version,digest`, alias, current+1, req.Digest, req.Content, actor).Scan(&receipt.Alias, &receipt.Version, &receipt.Digest)
	})
	if err != nil {
		return domain.ProjectMarkdownReceipt{}, err
	}
	return receipt, nil
}

func (s *Store) ReadProjectMarkdown(ctx context.Context, actor string, host *project.Host, selected domain.ProjectMarkdownReceipt) (domain.ProjectMarkdown, error) {
	var doc domain.ProjectMarkdown
	root, err := markdownRoot(actor, host)
	if err != nil {
		return doc, err
	}
	if err = selected.Validate(); err != nil {
		return doc, err
	}
	// A left join distinguishes a wrong binding from a missing selection in
	// one snapshot. The digest is part of the selection, not a lookup hint.
	var alias, digest, author *string
	var version *int
	err = s.Pool.QueryRow(ctx, `SELECT m.alias,m.version,m.digest,m.content,m.author
		FROM bean_thread t LEFT JOIN bean_project_markdown m
		ON m.alias=$3 AND m.version=$4 AND m.digest=$5
		WHERE t.id=$1 AND t.bound_root=$2`, domain.Thread, root, selected.Alias, selected.Version, selected.Digest).Scan(&alias, &version, &digest, &doc.Content, &author)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.ProjectMarkdown{}, domain.Denied
	}
	if err != nil {
		return domain.ProjectMarkdown{}, err
	}
	if alias == nil {
		return domain.ProjectMarkdown{}, domain.Missing
	}
	if version == nil || digest == nil || author == nil || *author != "owner" {
		return domain.ProjectMarkdown{}, errors.New("invalid stored project Markdown metadata")
	}
	doc.ProjectMarkdownReceipt = domain.ProjectMarkdownReceipt{Alias: *alias, Version: *version, Digest: *digest}
	if doc.ProjectMarkdownReceipt != selected || doc.Validate() != nil {
		return domain.ProjectMarkdown{}, errors.New("invalid stored project Markdown")
	}
	return doc, nil
}
