package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/16deng/bean-agent/internal/store/postgres"
	"github.com/jackc/pgx/v5"
)

// Verify what an operator actually sees when a previously recorded file has changed.
func TestServeReportsMigrationDigestMismatch(t *testing.T) {
	dsn := database(t)
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	db, err := postgres.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	const name = "001.sql"
	stored := bytes.Repeat([]byte{0x5c}, sha256.Size)
	tag, err := conn.Exec(ctx, "UPDATE bean_migration_digests SET sha256=$1 WHERE name=$2", stored, name)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("could not prepare test receipt: count=%d err=%v", tag.RowsAffected(), err)
	}
	raw, err := os.ReadFile("../../internal/store/postgres/" + name)
	if err != nil {
		t.Fatal(err)
	}
	embedded := sha256.Sum256(raw)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	const owner = "synthetic-owner-value-that-must-remain-private"
	const main = "synthetic-main-value-that-must-remain-private"
	cmd := exec.CommandContext(ctx, exe, "serve")
	cmd.Env = []string{"BEAN_TEST_CLI=1", "BEAN_ADDR=127.0.0.1:0", "BEAN_DATABASE_URL=" + dsn, "BEAN_OWNER_TOKEN=" + owner, "BEAN_MAIN_TOKEN=" + main}
	output, err := cmd.CombinedOutput()
	if _, ok := err.(*exec.ExitError); !ok || ctx.Err() != nil {
		t.Fatalf("expected startup rejection, got %v, context %v", err, ctx.Err())
	}
	s := string(output)
	for _, required := range []string{"migration digest mismatch", name, hex.EncodeToString(embedded[:]), hex.EncodeToString(stored)} {
		if !strings.Contains(s, required) {
			t.Fatal("startup diagnostic did not identify the mismatch")
		}
	}
	for _, hidden := range []string{dsn, "postgres://", "CREATE TABLE", "BeanAgent listening", owner, main} {
		if strings.Contains(s, hidden) {
			t.Fatal("startup diagnostic included configuration, SQL or a false listening notice")
		}
	}
	var final []byte
	if err = conn.QueryRow(ctx, "SELECT sha256 FROM bean_migration_digests WHERE name=$1", name).Scan(&final); err != nil || !bytes.Equal(final, stored) {
		t.Fatalf("failed start changed saved digest: err=%v", err)
	}
}

// Unexpected PostgreSQL connection errors may carry secrets, so the generic message must stay in place.
func TestServeKeepsConfigurationErrorsPrivate(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, exe, "serve")
	cmd.Env = []string{"BEAN_TEST_CLI=1", "BEAN_ADDR=127.0.0.1:0", "BEAN_DATABASE_URL=postgres://%zz/synthetic-secret"}
	output, err := cmd.CombinedOutput()
	exit, ok := err.(*exec.ExitError)
	if !ok || ctx.Err() != nil || exit.ExitCode() != 1 || strings.TrimSpace(string(output)) != "cannot initialize BeanAgent database (check service configuration)" {
		t.Fatal("unexpected database failure did not retain the generic startup diagnostic")
	}
}
