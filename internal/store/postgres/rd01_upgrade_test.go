package postgres

import (
	"crypto/sha256"
	"io/fs"
	"testing"
	"testing/fstest"
)

func TestRD01ProjectUpgradePreservesHistory(t *testing.T) {
	const added = "zzz_rd01_projects.sql"
	c := newMigrationConn(t)
	names, err := fs.Glob(migrations, "*.sql")
	if err != nil {
		t.Fatal(err)
	}
	history := fstest.MapFS{}
	for _, name := range names {
		if name >= added {
			continue
		}
		b, err := migrations.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		history[name] = &fstest.MapFile{Data: b}
	}
	if err := runMigrationFiles(t.Context(), c, history); err != nil {
		t.Fatal(err)
	}
	if err := runMigrationFiles(t.Context(), c, migrations); err != nil {
		t.Fatal(err)
	}
	for name, file := range history {
		requireMigrationCompatReceipt(t, c, name, string(file.Data), "applied")
	}
	sql, err := migrations.ReadFile(added)
	if err != nil {
		t.Fatal(err)
	}
	requireMigrationCompatReceipt(t, c, added, string(sql), "applied")
	var count int
	if err := c.QueryRow(t.Context(), "SELECT count(*) FROM bean_projects").Scan(&count); err != nil || count != 0 {
		t.Fatalf("new registry: rows=%d err=%v", count, err)
	}
	t.Logf("preserved %d historical migration digests; %s sha256=%x", len(history), added, sha256.Sum256(sql))
}
