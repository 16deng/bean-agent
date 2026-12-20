package postgres

import (
	"context"
	"embed"
	"errors"
	"strconv"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/project"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed *.sql
var migrations embed.FS

type Store struct{ Pool *pgxpool.Pool }

func Open(ctx context.Context, dsn string) (*Store, error) {
	if dsn == "" {
		return nil, errors.New("database configuration is missing")
	}
	p, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return nil, err
	}
	s := &Store{Pool: p}
	err = pgx.BeginFunc(ctx, p, func(tx pgx.Tx) error {
		return applyMigrations(ctx, tx, migrations)
	})
	if err != nil {
		p.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() { s.Pool.Close() }

type queryer interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

func Revision(v string) (int, error) {
	n, e := strconv.Atoi(v)
	if e != nil || n < 1 || n > 2147483647 {
		return 0, domain.Invalid
	}
	return n, nil
}

func (s *Store) Bind(ctx context.Context, host *project.Host) error {
	t, e := s.Pool.Exec(ctx, "UPDATE bean_v2_thread SET bound_root=$1 WHERE bound_root IS NULL OR bound_root=$1", host.Identity())
	if e == nil && t.RowsAffected() != 1 {
		return domain.Denied
	}
	return e
}

func lockThread(ctx context.Context, tx pgx.Tx) error {
	var id string
	if err := tx.QueryRow(ctx, "SELECT id FROM bean_v2_thread WHERE id='main' FOR UPDATE").Scan(&id); err != nil {
		return err
	}
	return checkMainFence(ctx, tx)
}
