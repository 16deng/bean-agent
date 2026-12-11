package postgres

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestMigrationDigestCanceledBatch(t *testing.T) {
	// Keep the schema owner alive as the lock holder and observer.
	c := newMigrationConn(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	const (
		existing = "001_existing.sql"
		early    = "002_early.sql"
		blocked  = "003_blocked.sql"
		unlock   = "SELECT pg_advisory_unlock($1::bigint)"
	)
	marker := -(1 << 32) - int64(c.PgConn().PID()) // Distinct from production and other live holders.
	files := fstest.MapFS{existing: {Data: []byte("CREATE TABLE cancel_seed (id int);")}}
	if err := runMigrationFiles(ctx, c, files); err != nil {
		t.Fatal(err)
	}
	files[early] = &fstest.MapFile{Data: []byte("CREATE TABLE cancel_batch (id int);")}
	files[blocked] = &fstest.MapFile{Data: []byte(fmt.Sprintf(
		"INSERT INTO cancel_batch VALUES (1); SELECT pg_advisory_xact_lock(%d::bigint);", marker))}

	checkReceipts := func(names ...string) {
		t.Helper()
		type receipt struct{ Name, Digest, Origin string }
		rows, err := c.Query(ctx, `SELECT name, encode(sha256, 'hex'), origin FROM bean_migration_digests ORDER BY name`)
		if err != nil {
			t.Fatal(err)
		}
		got, err := pgx.CollectRows(rows, pgx.RowToStructByPos[receipt])
		if err != nil {
			t.Fatal(err)
		}
		want := make([]receipt, len(names))
		for i, name := range names {
			want[i] = receipt{name, fmt.Sprintf("%x", sha256.Sum256(files[name].Data)), "applied"}
		}
		if !slices.Equal(got, want) {
			t.Fatalf("receipts = %v, want %v", got, want)
		}
	}
	checkReceipts(existing)

	var schema string
	if err := c.QueryRow(ctx, "SELECT current_schema()").Scan(&schema); err != nil {
		t.Fatal(err)
	}
	runner, err := pgx.ConnectConfig(ctx, c.Config().Copy())
	if err != nil {
		t.Fatal(err)
	}
	migrationCtx, cancelMigration := context.WithCancel(ctx)
	var done chan struct{}
	locked := false
	defer func() {
		cancelMigration()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if locked {
			if _, err := c.Exec(ctx, unlock, marker); err != nil {
				t.Error(err)
			}
		}
		if done != nil {
			select {
			case <-done:
			case <-ctx.Done():
				t.Error("migration did not return after cancellation")
				return
			}
		}
		if err := runner.Close(ctx); err != nil {
			t.Error(err)
		}
	}()
	if _, err := runner.Exec(ctx, "SET search_path TO "+pgx.Identifier{schema}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Exec(ctx, "SELECT pg_advisory_lock($1::bigint)", marker); err != nil {
		t.Fatal(err)
	}
	locked = true

	pid := int32(runner.PgConn().PID())
	done = make(chan struct{})
	var migrationErr error
	go func() {
		migrationErr = runMigrationFiles(migrationCtx, runner, files)
		close(done)
	}()
	wait := func(desc, query string, premature <-chan struct{}) {
		t.Helper()
		ticker := time.NewTicker(10 * time.Millisecond)
		defer ticker.Stop()
		for {
			var ok bool
			if err := c.QueryRow(ctx, query, pid).Scan(&ok); err != nil {
				t.Fatalf("waiting for %s: %v", desc, err)
			}
			if ok {
				return
			}
			select {
			case <-premature:
				t.Fatalf("migration returned before reaching the marker: %v", migrationErr)
			case <-ticker.C:
			case <-ctx.Done():
				t.Fatalf("waiting for %s: %v", desc, ctx.Err())
			}
		}
	}
	wait("migration to block on the marker", `SELECT pg_backend_pid() = ANY(pg_blocking_pids($1))`, done)
	cancelMigration()
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("migration did not return after cancellation")
	}
	var unlocked bool
	if err := c.QueryRow(ctx, unlock, marker).Scan(&unlocked); err != nil || !unlocked {
		t.Fatalf("unlock marker: unlocked=%t, err=%v", unlocked, err)
	}
	locked = false
	// The client can return before PostgreSQL releases the transaction's locks.
	wait("transaction locks to be released", `SELECT NOT EXISTS (SELECT 1 FROM pg_locks WHERE pid = $1)`, nil)
	if !errors.Is(migrationErr, context.Canceled) {
		t.Fatalf("migration error = %v, want context cancellation", migrationErr)
	}

	var exists bool
	if err := c.QueryRow(ctx, `SELECT to_regclass('cancel_batch') IS NOT NULL`).Scan(&exists); err != nil || exists {
		t.Fatalf("earlier migration table after cancellation: exists=%t, err=%v", exists, err)
	}
	checkReceipts(existing)

	if err := runMigrationFiles(ctx, c, files); err != nil {
		t.Fatalf("retry migrations: %v", err)
	}
	var id int
	if err := c.QueryRow(ctx, "SELECT id FROM cancel_batch").Scan(&id); err != nil || id != 1 {
		t.Fatalf("retried batch inserted id %d (err %v), want 1", id, err)
	}
	checkReceipts(existing, early, blocked)
}
