package postgres

import (
	"context"
	"errors"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

const nativeSessionColumns = `launch_id, cli, pid, ready_at, exited_at, exit_code`

func scanNativeSession(row pgx.Row) (r domain.NativeSession, err error) {
	err = row.Scan(&r.LaunchID, &r.CLI, &r.PID, &r.ReadyAt, &r.ExitedAt, &r.ExitCode)
	return r, err
}

func (s *Store) ObserveNative(ctx context.Context, actor, id string, o domain.NativeObservation) (r domain.NativeSession, err error) {
	if actor != "owner" {
		return r, domain.Denied
	}
	if err = o.Validate(id); err != nil {
		return r, err
	}
	err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if o.Kind == "ready" {
			if _, e := tx.Exec(ctx, `INSERT INTO bean_native_sessions (thread_id, launch_id, pid, cli)
				VALUES ($1,$2,$3,$4) ON CONFLICT (launch_id) DO NOTHING`, domain.Thread, id, o.PID, o.CLI); e != nil {
				return e
			}
		}
		var e error
		r, e = scanNativeSession(tx.QueryRow(ctx, `SELECT `+nativeSessionColumns+`
			FROM bean_native_sessions WHERE thread_id=$1 AND launch_id=$2 FOR UPDATE`, domain.Thread, id))
		if errors.Is(e, pgx.ErrNoRows) {
			return domain.Missing
		}
		if e != nil {
			return e
		}
		if r.PID != o.PID || r.CLI != o.CLI {
			return domain.KeyConflict
		}
		if o.Kind == "ready" {
			return nil
		}
		if r.ExitCode != nil {
			if *r.ExitCode != *o.ExitCode {
				return domain.KeyConflict
			}
			return nil
		}
		r, e = scanNativeSession(tx.QueryRow(ctx, `UPDATE bean_native_sessions
			SET exited_at=clock_timestamp(), exit_code=$3 WHERE thread_id=$1 AND launch_id=$2
			RETURNING `+nativeSessionColumns, domain.Thread, id, *o.ExitCode))
		return e
	})
	if err != nil {
		return domain.NativeSession{}, err
	}
	return r, nil
}

func (s *Store) NativeSession(ctx context.Context, actor, id string) (domain.NativeSession, error) {
	if actor != "owner" && actor != "main" {
		return domain.NativeSession{}, domain.Denied
	}
	if !domain.ValidNativeLaunchID(id) {
		return domain.NativeSession{}, domain.Invalid
	}
	r, err := scanNativeSession(s.Pool.QueryRow(ctx, `SELECT `+nativeSessionColumns+` FROM bean_native_sessions
		WHERE thread_id=$1 AND launch_id=$2`, domain.Thread, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.NativeSession{}, domain.Missing
	}
	return r, err
}

func (s *Store) NativeSessions(ctx context.Context, actor string) (domain.NativeSessionList, error) {
	if actor != "owner" && actor != "main" {
		return domain.NativeSessionList{}, domain.Denied
	}
	list := domain.NativeSessionList{ThreadID: domain.Thread, Sessions: make([]domain.NativeSession, 0, 50)}
	rows, err := s.Pool.Query(ctx, `SELECT `+nativeSessionColumns+` FROM bean_native_sessions
		WHERE thread_id=$1 ORDER BY ready_at DESC, launch_id DESC LIMIT 50`, domain.Thread)
	if err != nil {
		return list, err
	}
	defer rows.Close()
	for rows.Next() {
		r, err := scanNativeSession(rows)
		if err != nil {
			return list, err
		}
		list.Sessions = append(list.Sessions, r)
	}
	return list, rows.Err()
}
