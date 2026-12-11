package postgres

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestMigrationDigestReceiptAndDrift(t *testing.T) {
	ctx := t.Context()
	c := newMigrationConn(t)
	const (
		name   = "002.sql"
		marker = "digest-receipt-comment"
		body   = "\r\n \t\r\nCREATE TABLE digest_receipt_effect (id integer);\r\n" +
			"INSERT INTO digest_receipt_effect VALUES (1); \t\r\n"
		original    = "-- " + marker + " A" + body
		changed     = "-- " + marker + " B" + body
		stagedTable = "digest_drift_effect"
	)
	want := sha256.Sum256([]byte(original))
	files := fstest.MapFS{name: {Data: []byte(original)}}

	checkState := func() {
		t.Helper()
		assertOnlyAppliedMigrationDigest(t, c, name, want)
		var rows int64
		if err := c.QueryRow(ctx, "SELECT count(*) FROM digest_receipt_effect").Scan(&rows); err != nil {
			t.Fatalf("count migration effect rows: %v", err)
		}
		if rows != 1 {
			t.Errorf("migration effect row count = %d, want 1", rows)
		}
	}

	if err := runMigrationFiles(ctx, c, files); err != nil {
		t.Fatalf("apply fresh migration: %v", err)
	}
	checkState()

	// Executing the unchanged file again would fail at CREATE TABLE.
	if err := runMigrationFiles(ctx, c, files); err != nil {
		t.Fatalf("reopen with unchanged migration: %v", err)
	}
	checkState()

	// The pending file sorts before the applied file with the one-byte comment edit.
	err := runMigrationFiles(ctx, c, fstest.MapFS{
		"001.sql": {Data: []byte("CREATE TABLE " + stagedTable + " (id integer);")},
		name:      {Data: []byte(changed)},
	})
	var mismatch *MigrationDigestError
	if !errors.As(err, &mismatch) || mismatch == nil {
		t.Fatalf("drift error = %T (%v), want *MigrationDigestError", err, err)
	}
	msg := mismatch.Error()
	changedSum := sha256.Sum256([]byte(changed))
	for _, part := range []string{
		"migration digest mismatch", name,
		hex.EncodeToString(want[:]), hex.EncodeToString(changedSum[:]),
	} {
		if !strings.Contains(msg, part) {
			t.Errorf("MigrationDigestError.Error() is missing %q", part)
		}
	}
	for _, fragment := range []string{
		marker, "digest_receipt_effect", stagedTable, "CREATE TABLE", "INSERT INTO",
		"/" + name, `\` + name, "postgres://", "postgresql://", "password=",
	} {
		if strings.Contains(msg, fragment) {
			t.Errorf("MigrationDigestError.Error() exposed unexpected detail %q", fragment)
		}
	}

	assertMigrationDigestTableAbsent(t, c, stagedTable)
	checkState()
}

func TestMigrationDigestBatchRollback(t *testing.T) {
	ctx := t.Context()
	c := newMigrationConn(t)
	const (
		seedName = "001.sql"
		seedSQL  = "SELECT 1;\n"
		table    = "digest_batch_effect"
	)
	// Seed a committed receipt so both registries remain queryable after rollback.
	files := fstest.MapFS{seedName: {Data: []byte(seedSQL)}}
	if err := runMigrationFiles(ctx, c, files); err != nil {
		t.Fatalf("apply seed migration: %v", err)
	}
	want := sha256.Sum256([]byte(seedSQL))
	assertOnlyAppliedMigrationDigest(t, c, seedName, want)

	files["002.sql"] = &fstest.MapFile{Data: []byte("CREATE TABLE " + table + " (id integer NOT NULL);")}
	files["003.sql"] = &fstest.MapFile{Data: []byte("INSERT INTO " + table + " (id) VALUES (NULL);")}

	// The not-null violation proves the earlier CREATE ran in this batch.
	err := runMigrationFiles(ctx, c, files)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr == nil || pgErr.Code != "23502" || pgErr.TableName != table {
		t.Fatalf("batch error = %T (%v), want PostgreSQL not-null violation on %s", err, err, table)
	}

	assertMigrationDigestTableAbsent(t, c, table)
	assertOnlyAppliedMigrationDigest(t, c, seedName, want)
}

func assertOnlyAppliedMigrationDigest(t *testing.T, c *pgx.Conn, name string, want [sha256.Size]byte) {
	t.Helper()
	var got []byte
	var origin string
	var names, receipts int64
	if err := c.QueryRow(t.Context(), `
		SELECT d.sha256, d.origin,
		       (SELECT count(*) FROM bean_migrations),
		       (SELECT count(*) FROM bean_migration_digests)
		FROM bean_migration_digests AS d
		JOIN bean_migrations AS m ON m.name = d.name
		WHERE d.name = $1
	`, name).Scan(&got, &origin, &names, &receipts); err != nil {
		t.Fatalf("read migration receipt and registry counts for %q: %v", name, err)
	}
	if !bytes.Equal(got, want[:]) || origin != "applied" {
		t.Errorf("receipt for %q = (%x, %q), want (%x, %q)", name, got, origin, want, "applied")
	}
	if names != 1 || receipts != 1 {
		t.Errorf("registry counts = %d names and %d receipts, want one of each for %q", names, receipts, name)
	}
}

func assertMigrationDigestTableAbsent(t *testing.T, c *pgx.Conn, table string) {
	t.Helper()
	var absent bool
	if err := c.QueryRow(t.Context(), "SELECT to_regclass($1) IS NULL", table).Scan(&absent); err != nil {
		t.Fatalf("look up table %q after rollback: %v", table, err)
	}
	if !absent {
		t.Errorf("table %q survived rollback", table)
	}
}
