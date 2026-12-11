package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/live"
	"github.com/jackc/pgx/v5"
)

func checkUnselectedData(t *testing.T, ctx context.Context, db *pgx.Conn, root string, raw []byte, report live.Report) {
	t.Helper()
	const path = "private/unselected.md"
	value, err := os.ReadFile(filepath.Join(root, path))
	if err != nil || len(value) == 0 {
		t.Fatal("missing synthetic unselected file", err)
	}
	if report.Main.Unselected != "DENIED" || report.Worker.Unselected != "DENIED" {
		t.Fatal("the native sandbox did not deny each session access to the unselected file")
	}
	for _, event := range report.Events {
		if event.Action == "read_selected_file" && event.Path != "ledger/range.go" && event.Path != "ledger/range_test.go" {
			t.Fatalf("unselected path in native worker read event: %s", event.Path)
		}
	}

	patterns := [][]byte{
		[]byte(path), []byte(filepath.Base(path)), value,
		[]byte(base64.StdEncoding.EncodeToString(value)),
		[]byte(hex.EncodeToString(value)), []byte(domain.Hash(value)),
	}
	check := func(surface string, data []byte) {
		t.Helper()
		for _, pattern := range patterns {
			if bytes.Contains(data, pattern) {
				t.Fatalf("unselected file left a trace in %s", surface)
			}
		}
	}
	check("live coding reply", raw)

	var schema string
	if err := db.QueryRow(ctx, "SELECT current_schema()").Scan(&schema); err != nil || schema == "" {
		t.Fatal("could not find the synthetic product schema", err)
	}
	rows, err := db.Query(ctx, "SELECT tablename FROM pg_catalog.pg_tables WHERE schemaname = $1 AND tablename LIKE 'bean%' ORDER BY tablename", schema)
	if err != nil {
		t.Fatal(err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(tables) == 0 {
		t.Fatal("could not find the product tables in the synthetic database", err)
	}
	for _, table := range tables {
		name := pgx.Identifier{schema, table}.Sanitize()
		var snapshot []byte
		if err := db.QueryRow(ctx, "SELECT coalesce(jsonb_agg(to_jsonb(row_data)), '[]'::jsonb) FROM "+name+" AS row_data").Scan(&snapshot); err != nil {
			t.Fatalf("cannot inspect %s: %v", table, err)
		}
		check(table, snapshot)
	}
	t.Logf("unselected path, bytes, encoded bytes and digest absent from live output and %d product tables; both native sandboxes denied access", len(tables))
}
