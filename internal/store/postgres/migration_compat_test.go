package postgres

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"
)

func TestMigrationCompatLegacyWriter(t *testing.T) {
	c := newMigrationConn(t)
	ctx := t.Context()

	if _, err := c.Exec(ctx, "CREATE TABLE bean_migrations (name text PRIMARY KEY)"); err != nil {
		t.Fatal(err)
	}
	applyLegacy := func(name, sql string) {
		t.Helper()
		if _, err := c.Exec(ctx, sql); err != nil {
			t.Fatalf("legacy SQL %q: %v", name, err)
		}
		if _, err := c.Exec(ctx, "INSERT INTO bean_migrations VALUES($1)", name); err != nil {
			t.Fatalf("legacy insert %q: %v", name, err)
		}
		// A positional INSERT can still succeed with extra trailing columns.
		var got string
		if err := c.QueryRow(ctx, "SELECT * FROM bean_migrations WHERE name=$1", name).Scan(&got); err != nil || got != name {
			t.Fatalf("single-column legacy row %q: got %q, err %v", name, got, err)
		}
	}

	// The first script cannot recreate its table, and the second cannot insert its marker twice.
	const beforeName = "001_before_setup.sql"
	const beforeSQL = "CREATE TABLE compat_legacy_markers (marker text PRIMARY KEY);\n" +
		"INSERT INTO compat_legacy_markers VALUES ('before');\n"
	const afterName = "002_after_setup.sql"
	const afterSQL = "INSERT INTO compat_legacy_markers VALUES ('after');\n"

	applyLegacy(beforeName, beforeSQL)
	files := fstest.MapFS{beforeName: {Data: []byte(beforeSQL)}}
	if err := runMigrationFiles(ctx, c, files); err != nil {
		t.Fatalf("first digest-aware open: %v", err)
	}
	requireMigrationCompatReceipt(t, c, beforeName, beforeSQL, "local_baseline")

	// An old writer can still register a migration that this binary lacks.
	applyLegacy(afterName, afterSQL)
	if err := runMigrationFiles(ctx, c, files); err != nil {
		t.Fatalf("open without the later legacy file: %v", err)
	}
	var hasDigest bool
	if err := c.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM bean_migration_digests WHERE name=$1)
		FROM bean_migrations WHERE name=$1`, afterName).Scan(&hasDigest); err != nil || hasDigest {
		t.Fatalf("unknown migration %q should retain its name without a digest: has digest %t, err %v", afterName, hasDigest, err)
	}

	files[afterName] = &fstest.MapFile{Data: []byte(afterSQL)}
	for i := 0; i < 2; i++ {
		if err := runMigrationFiles(ctx, c, files); err != nil {
			t.Fatalf("open %d with both legacy files: %v", i+1, err)
		}
		requireMigrationCompatReceipt(t, c, beforeName, beforeSQL, "local_baseline")
		requireMigrationCompatReceipt(t, c, afterName, afterSQL, "local_baseline")
	}

	// An extra newline changes the bytes without changing the SQL's meaning.
	files[beforeName] = &fstest.MapFile{Data: []byte(beforeSQL + "\n")}
	requireMigrationCompatMismatch(t, runMigrationFiles(ctx, c, files))
	requireMigrationCompatReceipt(t, c, beforeName, beforeSQL, "local_baseline")
	var markers int
	if err := c.QueryRow(ctx, "SELECT count(*) FROM compat_legacy_markers WHERE marker IN ('before', 'after')").Scan(&markers); err != nil || markers != 2 {
		t.Fatalf("legacy markers: got %d, want 2, err %v", markers, err)
	}
}

func TestMigrationCompatSiblingBinary(t *testing.T) {
	c := newMigrationConn(t)
	ctx := t.Context()

	const name = "001_branch_only.sql"
	const sql = "CREATE TABLE compat_branch_markers (marker text PRIMARY KEY);\n" +
		"INSERT INTO compat_branch_markers VALUES ('branch');\n"
	original := fstest.MapFS{name: {Data: []byte(sql)}}
	checkBranchState := func() {
		t.Helper()
		requireMigrationCompatReceipt(t, c, name, sql, "applied")
		var marker string
		if err := c.QueryRow(ctx, "SELECT marker FROM compat_branch_markers").Scan(&marker); err != nil || marker != "branch" {
			t.Fatalf("branch SQL effect: got %q, want branch, err %v", marker, err)
		}
	}

	if err := runMigrationFiles(ctx, c, original); err != nil {
		t.Fatalf("apply branch migration: %v", err)
	}
	checkBranchState()
	if err := runMigrationFiles(ctx, c, fstest.MapFS{}); err != nil {
		t.Fatalf("open sibling without branch file: %v", err)
	}
	checkBranchState()

	changed := fstest.MapFS{name: {Data: []byte(sql + "\n")}}
	requireMigrationCompatMismatch(t, runMigrationFiles(ctx, c, changed))
	checkBranchState()
	if err := runMigrationFiles(ctx, c, original); err != nil {
		t.Fatalf("open with the original branch bytes restored: %v", err)
	}
	checkBranchState()
}

func requireMigrationCompatReceipt(t *testing.T, c *pgx.Conn, name, sql, wantOrigin string) {
	t.Helper()
	want := sha256.Sum256([]byte(sql))
	var got []byte
	var origin string
	if err := c.QueryRow(t.Context(), `
		SELECT d.sha256, d.origin FROM bean_migration_digests AS d
		JOIN bean_migrations AS m ON m.name=d.name
		WHERE d.name=$1`, name).Scan(&got, &origin); err != nil {
		t.Fatalf("read receipt for %q: %v", name, err)
	}
	if !bytes.Equal(got, want[:]) || origin != wantOrigin {
		t.Fatalf("receipt for %q: got %x (%s), want %x (%s)", name, got, origin, want, wantOrigin)
	}
}

func requireMigrationCompatMismatch(t *testing.T, err error) {
	t.Helper()
	var mismatch *MigrationDigestError
	if !errors.As(err, &mismatch) {
		t.Fatalf("changed migration: got %v (%T), want *MigrationDigestError", err, err)
	}
}
