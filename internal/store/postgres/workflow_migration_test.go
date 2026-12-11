package postgres

import (
	"errors"
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const workflowMigration = "zzz_rd02_workflow_and_memory.sql"

func TestRD02WorkflowMigrationUpgradesRegisteredLedger(t *testing.T) {
	conn := newMigrationConn(t)
	ctx := t.Context()
	files, err := fs.Glob(migrations, "*.sql")
	if err != nil {
		t.Fatal(err)
	}
	prior := make(fstest.MapFS)
	for _, name := range files {
		if name >= workflowMigration {
			continue
		}
		body, err := migrations.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		prior[name] = &fstest.MapFile{Data: body}
	}
	if err := runMigrationFiles(ctx, conn, prior); err != nil {
		t.Fatalf("open RD-01 database: %v", err)
	}
	if _, err := conn.Exec(ctx, `INSERT INTO bean_projects(project_id, name, initial_commit, created_by)
		VALUES ('proj_existing', 'existing project', repeat('a', 40), 'owner')`); err != nil {
		t.Fatal(err)
	}
	var beforeCursor int64
	if err := conn.QueryRow(ctx, `INSERT INTO bean_events(kind, actor, detail)
		VALUES ('commented', 'owner', 'legacy fixture') RETURNING thread_seq`).Scan(&beforeCursor); err != nil {
		t.Fatal(err)
	}
	for name, file := range prior {
		requireMigrationCompatReceipt(t, conn, name, string(file.Data), "applied")
	}
	if err := runMigrationFiles(ctx, conn, migrations); err != nil {
		t.Fatalf("upgrade RD-01 database: %v", err)
	}
	if err := runMigrationFiles(ctx, conn, migrations); err != nil {
		t.Fatalf("open upgraded database again: %v", err)
	}
	for name, file := range prior {
		requireMigrationCompatReceipt(t, conn, name, string(file.Data), "applied")
	}
	body, err := migrations.ReadFile(workflowMigration)
	if err != nil {
		t.Fatal(err)
	}
	requireMigrationCompatReceipt(t, conn, workflowMigration, string(body), "applied")

	var preservedName, preservedDetail string
	if err := conn.QueryRow(ctx, `SELECT name FROM bean_projects WHERE project_id='proj_existing'`).Scan(&preservedName); err != nil || preservedName != "existing project" {
		t.Fatalf("registered project after upgrade: %q (%v)", preservedName, err)
	}
	if err := conn.QueryRow(ctx, `SELECT detail FROM bean_events WHERE thread_seq=$1`, beforeCursor).Scan(&preservedDetail); err != nil || preservedDetail != "legacy fixture" {
		t.Fatalf("legacy event after upgrade: %q (%v)", preservedDetail, err)
	}
	var afterCursor int64
	if err := conn.QueryRow(ctx, `INSERT INTO bean_events(kind, actor, detail)
		VALUES ('commented', 'owner', 'legacy write after upgrade') RETURNING thread_seq`).Scan(&afterCursor); err != nil || afterCursor != beforeCursor+1 {
		t.Fatalf("legacy write after upgrade: cursor %d after %d (%v)", afterCursor, beforeCursor, err)
	}
	for _, table := range []string{
		"bean_v2_plans", "bean_v2_issues", "bean_v2_runs", "bean_v2_deliveries",
		"bean_v2_notes", "bean_v2_shared_notes", "bean_v2_work_notes", "bean_v2_knowledge_reads",
	} {
		var rows int
		if err := conn.QueryRow(ctx, "SELECT count(*) FROM "+pgx.Identifier{table}.Sanitize()).Scan(&rows); err != nil || rows != 0 {
			t.Fatalf("new table %s after legacy upgrade and write: %d rows (%v)", table, rows, err)
		}
	}
}

func TestRD02WorkflowMemoryConstraints(t *testing.T) {
	conn := newMigrationConn(t)
	ctx := t.Context()
	if err := runMigrationFiles(ctx, conn, migrations); err != nil {
		t.Fatalf("initialize database: %v", err)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO bean_projects(project_id, name, initial_commit, created_by) VALUES
		('proj_left', 'Left', repeat('a', 40), 'owner'), ('proj_right', 'Right', repeat('b', 40), 'owner')`)
	const insertPlan = `INSERT INTO bean_v2_plans(project_id, revision, digest, spec_json, status, created_by, approved_by, approved_at)
		VALUES ($1, $2, repeat('a', 64), '{}', 'approved', 'main', $3, now())`
	exec(insertPlan, "proj_left", 1, "owner")
	exec(insertPlan, "proj_right", 1, "owner")
	exec(`INSERT INTO bean_v2_plans(project_id, revision, digest, spec_json, status, created_by)
		VALUES ('proj_left', 2, repeat('b', 64), '{}', 'draft', 'main')`)
	const insertIssue = `INSERT INTO bean_v2_issues(issue_id, project_id, plan_revision, issue_key, parent_issue_key, title, role, depends_on, write_paths, checks_json, status)
		VALUES ($1, $2, 1, $3, $4, 'fixture', 'developer', $5, ARRAY['docs/fixture.md'], '[]', 'pending')`
	if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, insertIssue, "issue-child", "proj_left", "child", "root", []string{"root"}); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, insertIssue, "issue-left", "proj_left", "root", nil, []string{})
		return err
	}); err != nil {
		t.Fatalf("freeze child and parent in one transaction: %v", err)
	}
	exec(insertIssue, "issue-right", "proj_right", "root", nil, []string{})
	const insertRun = `INSERT INTO bean_v2_runs(run_id, issue_id, attempt, kind, idempotency_key, request_payload_sha256, target_delivery_id, target_delivery_sha256, status)
		VALUES ($1, $2, $3, $4, $5, repeat('a', 64), $6, $7, 'queued')`
	exec(insertRun, "run-left", "issue-left", 1, "execute", "key-left", nil, nil)
	exec(insertRun, "run-right", "issue-right", 1, "execute", "key-left", nil, nil)
	const insertDelivery = `INSERT INTO bean_v2_deliveries(delivery_id, run_id, issue_id, attempt, completion_key, payload_sha256, patch_text, patch_sha256, delivery_digest, checks_json, summary)
		VALUES ($1, $2, $3, $4, 'completion', repeat('a', 64), 'fixture patch', repeat('b', 64), repeat('c', 64), '[]', 'fixture')`
	exec(insertDelivery, "delivery-left", "run-left", "issue-left", 1)
	exec(insertDelivery, "delivery-right", "run-right", "issue-right", 1)
	targetDigest := strings.Repeat("c", 64)
	exec(insertRun, "review-left", "issue-left", 2, "review", "key-review", "delivery-left", targetDigest)
	exec(`UPDATE bean_v2_deliveries SET review_run_id='review-left', review_verdict='approved' WHERE delivery_id='delivery-left'`)
	exec(insertRun, "run-left-new", "issue-left", 4, "execute", "key-left-new", nil, nil)
	exec(insertDelivery, "delivery-left-new", "run-left-new", "issue-left", 4)
	exec(insertRun, "run-left-unreported", "issue-left", 5, "execute", "key-left-unreported", nil, nil)
	exec(`UPDATE bean_v2_issues SET current_delivery_id='delivery-left' WHERE issue_id='issue-left'`)
	const insertNote = `INSERT INTO bean_v2_notes(project_id, alias, version, content, sha256, source_json, created_by)
		VALUES ('proj_left', 'guide', $1, $2, repeat('d', 64), '{}', $3)`
	exec(insertNote, 1, "project guide", "owner")
	exec(`INSERT INTO bean_v2_shared_notes(project_id, alias, version, sha256) VALUES ('proj_left', 'guide', 1, repeat('d', 64))`)
	const insertWorkNote = `INSERT INTO bean_v2_work_notes(note_id, project_id, issue_id, run_id, body, created_by)
		VALUES ($1, $2, 'issue-left', $3, $4, 'worker-fixture')`
	exec(insertWorkNote, "note-left", "proj_left", "run-left", "worker note")
	const insertRead = `INSERT INTO bean_v2_knowledge_reads(run_id, note_sha256, level, layer_sha256, bytes_read)
		VALUES ($1, repeat('d', 64), $2, repeat('e', 64), $3)`
	exec(insertRead, "run-left", "title", 12)

	const foreignKey = "23503"
	const duplicateKey = "23505"
	const checkViolation = "23514"
	for _, tc := range []struct {
		name, code, sql string
		args            []any
	}{
		{"unknown project plan", foreignKey, insertPlan, []any{"proj_missing", 1, "owner"}},
		{"main approval", checkViolation, insertPlan, []any{"proj_left", 3, "main"}},
		{"second approved revision", duplicateKey, `UPDATE bean_v2_plans SET status='approved', approved_by='owner', approved_at=now() WHERE project_id='proj_left' AND revision=2`, nil},
		{"duplicate issue key", duplicateKey, insertIssue, []any{"issue-extra", "proj_left", "root", nil, []string{}}},
		{"parent from another project", foreignKey, insertIssue, []any{"issue-orphan", "proj_right", "child-of-left", "child", []string{}}},
		{"reused attempt for review", duplicateKey, insertRun, []any{"review-repeat", "issue-left", 1, "review", "key-new", "delivery-left", targetDigest}},
		{"reused run key", duplicateKey, insertRun, []any{"run-repeat", "issue-left", 3, "execute", "key-left", nil, nil}},
		{"review without target", checkViolation, insertRun, []any{"review-missing", "issue-left", 3, "review", "key-new", nil, nil}},
		{"review with another issue delivery", foreignKey, `INSERT INTO bean_v2_runs(run_id, issue_id, attempt, kind, idempotency_key, request_payload_sha256, target_delivery_id, target_delivery_sha256, status)
			VALUES ('review-cross', 'issue-left', 3, 'review', 'key-new', repeat('a', 64), 'delivery-right', repeat('c', 64), 'queued')`, nil},
		{"review with changed target digest", foreignKey, `UPDATE bean_v2_runs SET target_delivery_sha256=repeat('d', 64) WHERE run_id='review-left'`, nil},
		{"delivery switched issue", foreignKey, insertDelivery, []any{"delivery-cross", "run-left-unreported", "issue-right", 5}},
		{"delivery switched attempt", foreignKey, insertDelivery, []any{"delivery-wrong-attempt", "run-left", "issue-left", 2}},
		{"review copied to replacement delivery", foreignKey, `UPDATE bean_v2_deliveries SET review_run_id='review-left', review_verdict='approved' WHERE delivery_id='delivery-left-new'`, nil},
		{"current delivery from another issue", foreignKey, `UPDATE bean_v2_issues SET current_delivery_id='delivery-right' WHERE issue_id='issue-left'`, nil},
		{"shared note with wrong digest", foreignKey, `INSERT INTO bean_v2_shared_notes(project_id, alias, version, sha256) VALUES ('proj_left', 'guide', 1, repeat('e', 64))`, nil},
		{"published note over byte limit", checkViolation, `INSERT INTO bean_v2_notes(project_id, alias, version, content, sha256, source_json, created_by)
			VALUES ('proj_left', 'guide', 2, repeat('笔', 2731), repeat('d', 64), '{}', 'owner')`, nil},
		{"main published note", checkViolation, insertNote, []any{2, "project guide update", "main"}},
		{"work note from another project", foreignKey, insertWorkNote, []any{"note-cross", "proj_right", "run-left", "worker note"}},
		{"work note from another issue run", foreignKey, insertWorkNote, []any{"note-cross-run", "proj_left", "run-right", "worker note"}},
		{"work note over byte limit", checkViolation, insertWorkNote, []any{"note-oversize", "proj_left", "run-left", strings.Repeat("笔", 2731)}},
		{"unknown knowledge layer", checkViolation, insertRead, []any{"run-left", "other", 12}},
		{"negative bytes read", checkViolation, insertRead, []any{"run-left", "summary", -1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := conn.Exec(t.Context(), tc.sql, tc.args...)
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != tc.code {
				t.Fatalf("expected PostgreSQL error %s, got %v", tc.code, err)
			}
		})
	}
	exec(`UPDATE bean_v2_plans SET status='superseded' WHERE project_id='proj_left' AND revision=1`)
	exec(`UPDATE bean_v2_plans SET status='approved', approved_by='owner', approved_at=now() WHERE project_id='proj_left' AND revision=2`)
}
