package postgres

import (
	"crypto/sha256"
	"errors"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"
)

func TestMigrationDigestSchemaIsolation(t *testing.T) {
	left, right := newMigrationConn(t), newMigrationConn(t)
	const filename = "001_schema_isolation.sql"
	leftSQL := []byte("CREATE TABLE migration_schema_probe AS SELECT 1 AS marker;")
	rightSQL := []byte("CREATE TABLE migration_schema_probe AS SELECT 2 AS marker;")
	leftFiles := fstest.MapFS{filename: {Data: leftSQL}}
	rightFiles := fstest.MapFS{filename: {Data: rightSQL}}

	apply := func(c *pgx.Conn, files fstest.MapFS) {
		t.Helper()
		if err := runMigrationFiles(t.Context(), c, files); err != nil {
			t.Fatalf("run migrations: %v", err)
		}
	}
	check := func(c *pgx.Conn, sql []byte, wantMarker int32) [sha256.Size]byte {
		t.Helper()
		var digest []byte
		var origin string
		var marker int32
		var receipts int64
		if err := c.QueryRow(t.Context(), `
			SELECT sha256, origin, (SELECT marker FROM migration_schema_probe), count(*) OVER ()
			FROM bean_migration_digests
		`).Scan(&digest, &origin, &marker, &receipts); err != nil {
			t.Fatalf("read schema with marker %d: %v", wantMarker, err)
		}
		if len(digest) != sha256.Size {
			t.Fatalf("schema %d: digest is %d bytes, want %d", wantMarker, len(digest), sha256.Size)
		}
		got, want := [sha256.Size]byte(digest), sha256.Sum256(sql)
		if receipts != 1 || origin != "applied" || got != want {
			t.Fatalf("schema %d: got %d receipt(s), origin %q, digest %x; want one applied receipt with digest %x", wantMarker, receipts, origin, got, want)
		}
		if marker != wantMarker {
			t.Fatalf("schema marker = %d, want %d", marker, wantMarker)
		}
		return got
	}

	apply(left, leftFiles)
	apply(right, rightFiles)
	if check(left, leftSQL, 1) == check(right, rightSQL, 2) {
		t.Fatal("different schema-local SQL produced identical receipts")
	}

	// Each schema can reopen with its own unchanged files.
	apply(left, leftFiles)
	apply(right, rightFiles)

	var drift *MigrationDigestError
	if err := runMigrationFiles(t.Context(), left, rightFiles); !errors.As(err, &drift) {
		t.Fatalf("applying the right schema's files to the left: got %v, want *MigrationDigestError", err)
	}
	check(left, leftSQL, 1)
	check(right, rightSQL, 2)
}
