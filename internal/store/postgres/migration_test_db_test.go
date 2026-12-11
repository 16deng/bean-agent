package postgres

import (
	"context"
	"crypto/rand"
	"io/fs"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// Each test owns a fresh schema on the test connection. The service DSN is never used.
func newMigrationConn(t *testing.T) *pgx.Conn {
	t.Helper()
	dsn := os.Getenv("BEAN_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("run with sh scripts/test-postgres.sh for real PostgreSQL")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := conn.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	schema := pgx.Identifier{"ba_migration_" + strings.ToLower(rand.Text())}.Sanitize()
	if _, err = conn.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := conn.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Error(err)
		}
	})
	if _, err = conn.Exec(ctx, "SET search_path TO "+schema); err != nil {
		t.Fatal(err)
	}
	return conn
}

func runMigrationFiles(ctx context.Context, c *pgx.Conn, files fs.FS) error {
	return pgx.BeginFunc(ctx, c, func(tx pgx.Tx) error {
		return applyMigrations(ctx, tx, files)
	})
}
