package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/16deng/bean-agent/internal/store/postgres"
	"github.com/jackc/pgx/v5"
)

func TestMigrationDigestConcurrentOpen(t *testing.T) {
	dsn := database(t)
	ctx, cancel := context.WithTimeout(t.Context(), 18*time.Second)
	defer cancel()

	files, err := filepath.Glob("../../internal/store/postgres/*.sql")
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatal("no PostgreSQL migration files found")
	}
	want := make(map[string][sha256.Size]byte, len(files))
	for _, file := range files {
		contents, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		want[filepath.Base(file)] = sha256.Sum256(contents)
	}

	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal("invalid test database URL")
	}
	app := "bean_digest_" + rand.Text()
	q := u.Query()
	q.Set("application_name", app)
	q.Set("connect_timeout", "5") // Bound pgxpool's background connection attempts too.
	u.RawQuery = q.Encode()
	workerDSN := u.String()

	blocker, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect migration lock holder (error type %T)", err)
	}
	var tx pgx.Tx
	var observer *pgx.Conn
	var workers sync.WaitGroup
	defer func() {
		cancel()
		cleanup, stop := context.WithTimeout(context.Background(), 2*time.Second)
		defer stop()
		if tx != nil {
			_ = tx.Rollback(cleanup)
		}
		_ = blocker.Close(cleanup)
		if observer != nil {
			_ = observer.Close(cleanup)
		}
		workers.Wait()
	}()

	observer, err = pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect migration lock observer (error type %T)", err)
	}
	tx, err = blocker.Begin(ctx)
	if err != nil {
		t.Fatalf("begin migration lock holder transaction: %v", err)
	}
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(1760123401)"); err != nil {
		t.Fatalf("hold migration advisory lock: %v", err)
	}

	const callers = 2
	results := make(chan error, callers)
	for range callers {
		workers.Add(1)
		go func() {
			defer workers.Done()
			store, err := postgres.Open(ctx, workerDSN)
			if store != nil {
				store.Pool.Close()
			}
			results <- err
		}()
	}

	// Match our sessions' ungranted bigint lock requests, regardless of
	// where other packages' sessions are in the same lock queue.
	const countWaiters = `
		SELECT count(DISTINCT l.pid)
		FROM pg_catalog.pg_locks AS l
		JOIN pg_catalog.pg_stat_activity AS a ON a.pid = l.pid
		WHERE a.application_name = $1 AND a.datname = current_database()
		  AND l.locktype = 'advisory' AND l.mode = 'ExclusiveLock' AND NOT l.granted
		  AND l.classid = 0 AND l.objid = 1760123401 AND l.objsubid = 1`
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		var n int
		if err := observer.QueryRow(ctx, countWaiters, app).Scan(&n); err != nil {
			t.Fatalf("query migration lock waiters: %v", err)
		}
		if n == callers {
			break
		}
		select {
		case err := <-results:
			t.Fatalf("postgres.Open returned before the blocker committed (error type %T)", err)
		case <-ctx.Done():
			t.Fatalf("observed %d of %d migration lock waiters: %v", n, callers, ctx.Err())
		case <-ticker.C:
		}
	}

	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("release migration advisory lock: %v", err)
	}
	for range callers {
		select {
		case err := <-results:
			if err != nil {
				t.Fatalf("postgres.Open failed after lock release (error type %T)", err)
			}
		case <-ctx.Done():
			t.Fatalf("waiting for postgres.Open: %v", ctx.Err())
		}
	}

	rows, err := observer.Query(ctx, `
		SELECT name, d.sha256, COALESCE(d.origin, ''), m.name IS NOT NULL
		FROM bean_migration_digests AS d
		FULL JOIN bean_migrations AS m USING (name)`)
	if err != nil {
		t.Fatalf("query migration receipts: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var name, origin string
		var digest []byte
		var recorded bool
		if err := rows.Scan(&name, &digest, &origin, &recorded); err != nil {
			t.Fatalf("scan migration receipt: %v", err)
		}
		expected, ok := want[name]
		if !ok {
			t.Fatalf("unexpected or duplicate migration entry %q", name)
		}
		if !recorded {
			t.Fatalf("migration %q missing from bean_migrations", name)
		}
		if origin != "applied" || !bytes.Equal(digest, expected[:]) {
			t.Fatalf("migration %q: got origin %q and SHA-256 %x; want applied and %x", name, origin, digest, expected)
		}
		delete(want, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read migration receipts: %v", err)
	}
	for name := range want {
		t.Errorf("missing migration receipt for %q", name)
	}
}
