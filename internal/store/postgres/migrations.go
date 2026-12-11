package postgres

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"sort"

	"github.com/jackc/pgx/v5"
)

// MigrationDigestError reports that a local migration differs from its recorded digest.
type MigrationDigestError struct {
	Name   string
	Stored [sha256.Size]byte
	Local  [sha256.Size]byte
}

func (e *MigrationDigestError) Error() string {
	return fmt.Sprintf("migration digest mismatch for %q: stored=%x local=%x", e.Name, e.Stored, e.Local[:])
}

func applyMigrations(ctx context.Context, tx pgx.Tx, scripts fs.FS) error {
	// Serialize migration discovery and application across simultaneous starts.
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(1760123401)"); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, "CREATE TABLE IF NOT EXISTS bean_migrations (name text PRIMARY KEY)"); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `CREATE TABLE IF NOT EXISTS bean_migration_digests (
		name text PRIMARY KEY REFERENCES bean_migrations(name),
		sha256 bytea NOT NULL CHECK (octet_length(sha256) = 32),
		origin text NOT NULL CHECK (origin IN ('applied', 'local_baseline'))
	)`); err != nil {
		return err
	}

	files, err := fs.Glob(scripts, "*.sql")
	if err != nil {
		return err
	}
	sort.Strings(files)
	for _, name := range files {
		b, err := fs.ReadFile(scripts, name)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(b)

		// A missing name is pending. A known name with a NULL joined digest is from an older binary.
		var stored []byte
		err = tx.QueryRow(ctx, `SELECT d.sha256 FROM bean_migrations m
			LEFT JOIN bean_migration_digests d USING (name) WHERE m.name=$1`, name).Scan(&stored)
		origin := "applied"
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			if _, err := tx.Exec(ctx, string(b)); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, "INSERT INTO bean_migrations (name) VALUES ($1)", name); err != nil {
				return err
			}
		case err != nil:
			return err
		case stored == nil:
			origin = "local_baseline"
		case bytes.Equal(stored, sum[:]):
			continue
		case len(stored) != sha256.Size:
			return fmt.Errorf("invalid stored digest for migration %q", name)
		default:
			return &MigrationDigestError{Name: name, Stored: [sha256.Size]byte(stored), Local: sum}
		}

		if _, err := tx.Exec(ctx, "INSERT INTO bean_migration_digests (name, sha256, origin) VALUES ($1, $2, $3)", name, sum[:], origin); err != nil {
			return err
		}
	}
	return nil
}
