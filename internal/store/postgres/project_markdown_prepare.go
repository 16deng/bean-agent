package postgres

import (
	"context"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/project"
	"github.com/jackc/pgx/v5"
)

func (s *Store) PrepareProjectMarkdown(ctx context.Context, actor string, host *project.Host, req domain.ProjectMarkdownPreparation) (domain.PreparedProjectMarkdown, error) {
	if actor != "owner" && actor != "main" {
		return domain.PreparedProjectMarkdown{}, domain.Denied
	}
	root, err := projectMarkdownRoot(host)
	if err != nil {
		return domain.PreparedProjectMarkdown{}, err
	}
	if err = req.Validate(); err != nil {
		return domain.PreparedProjectMarkdown{}, err
	}
	notes := make([]domain.WorkNote, 0, len(req.Sources))
	err = pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead}, func(tx pgx.Tx) error {
		if err := checkMainFence(ctx, tx); err != nil {
			return err
		}
		if err := checkProjectMarkdownBinding(ctx, tx, root); err != nil {
			return err
		}
		for _, selected := range req.Sources {
			note, err := readWorkNote(ctx, tx, selected)
			if err != nil {
				return err
			}
			notes = append(notes, note)
		}
		return nil
	})
	if err != nil {
		return domain.PreparedProjectMarkdown{}, err
	}
	return domain.BuildProjectMarkdownDraft(req, notes)
}
