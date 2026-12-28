package postgres

import (
	"errors"
	"io/fs"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5/pgconn"
)

func expectMigrationPGError(t *testing.T, err error, code string) {
	t.Helper()
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != code {
		t.Fatalf("expected PostgreSQL error %s, got %v", code, err)
	}
}

func TestAgentRuntimeMigrationBackwardCompatible(t *testing.T) {
	conn := newMigrationConn(t)
	ctx := t.Context()
	const newMigration = "zzz_rd07_agent_runtime_skills.sql"
	allFiles, err := fs.Glob(migrations, "*.sql")
	if err != nil {
		t.Fatal(err)
	}
	prior := fstest.MapFS{}
	for _, name := range allFiles {
		if name >= newMigration {
			continue
		}
		body, err := migrations.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		prior[name] = &fstest.MapFile{Data: body}
	}
	if err := runMigrationFiles(ctx, conn, prior); err != nil {
		t.Fatalf("apply prior migrations: %v", err)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("exec %q: %v", sql, err)
		}
	}
	exec(`INSERT INTO bean_projects(project_id, name, initial_commit, created_by)
		VALUES ('proj_legacy', 'legacy', repeat('a', 40), 'owner')`)
	exec(`INSERT INTO bean_v2_plans(project_id, revision, digest, spec_json, status, created_by)
		VALUES ('proj_legacy', 1, repeat('b', 64), '{}', 'draft', 'main')`)
	exec(`INSERT INTO bean_v2_issues(issue_id, project_id, plan_revision, issue_key, title, role, write_paths, checks_json, status)
		VALUES ('issue-legacy', 'proj_legacy', 1, 'legacy', 'Legacy issue', 'developer', ARRAY['README.md'], '[]', 'pending')`)
	exec(`INSERT INTO bean_v2_runs(run_id, issue_id, attempt, kind, idempotency_key, request_payload_sha256, status)
		VALUES ('run-legacy', 'issue-legacy', 1, 'execute', 'legacy-key', repeat('c', 64), 'queued')`)
	exec(`INSERT INTO inbox_items(project_id, issue_id, kind, dedupe_key, title, summary)
		VALUES ('proj_legacy', 'issue-legacy', 'run_failed', 'legacy:dedupe', 'Legacy', 'legacy item')`)

	if err := runMigrationFiles(ctx, conn, migrations); err != nil {
		t.Fatalf("upgrade with new migration: %v", err)
	}
	if err := runMigrationFiles(ctx, conn, migrations); err != nil {
		t.Fatalf("reopen upgraded database: %v", err)
	}

	var planKind string
	var quickKey, quickPayload *string
	if err := conn.QueryRow(ctx, `SELECT plan_kind, quick_idempotency_key, quick_payload_sha256
		FROM bean_v2_plans WHERE project_id='proj_legacy' AND revision=1`).Scan(&planKind, &quickKey, &quickPayload); err != nil ||
		planKind != "formal" || quickKey != nil || quickPayload != nil {
		t.Fatalf("legacy plan defaults: kind=%q key=%v payload=%v err=%v", planKind, quickKey, quickPayload, err)
	}
	var assigned, reviewer *string
	var approvalMode, writeScope string
	if err := conn.QueryRow(ctx, `SELECT assigned_agent_id, reviewer_agent_id, approval_mode, write_scope
		FROM bean_v2_issues WHERE issue_id='issue-legacy'`).Scan(&assigned, &reviewer, &approvalMode, &writeScope); err != nil ||
		assigned != nil || reviewer != nil || approvalMode != "strict" || writeScope != "scoped" {
		t.Fatalf("legacy issue defaults: assigned=%v reviewer=%v mode=%q scope=%q err=%v",
			assigned, reviewer, approvalMode, writeScope, err)
	}
	var targetAgent *string
	var modelSnapshot, effortSnapshot, configSnapshot *string
	if err := conn.QueryRow(ctx, `SELECT target_agent_id, model_snapshot, reasoning_effort_snapshot, agent_config_sha256
		FROM bean_v2_runs WHERE run_id='run-legacy'`).Scan(&targetAgent, &modelSnapshot, &effortSnapshot, &configSnapshot); err != nil ||
		targetAgent != nil || modelSnapshot != nil || effortSnapshot != nil || configSnapshot != nil {
		t.Fatalf("legacy run defaults: target=%v model=%v effort=%v config=%v err=%v",
			targetAgent, modelSnapshot, effortSnapshot, configSnapshot, err)
	}
	var inboxIssue string
	var inboxPlanRevision *int
	if err := conn.QueryRow(ctx, `SELECT issue_id, plan_revision FROM inbox_items WHERE dedupe_key='legacy:dedupe'`).
		Scan(&inboxIssue, &inboxPlanRevision); err != nil || inboxIssue != "issue-legacy" || inboxPlanRevision != nil {
		t.Fatalf("legacy inbox item: issue=%q plan=%v err=%v", inboxIssue, inboxPlanRevision, err)
	}

	// New tables accept valid rows and keep their declared constraints.
	exec(`INSERT INTO bean_v2_runtimes
		(runtime_id, device, driver, display_name, config_json, capabilities_json, orchestrator_disable_level, status)
		VALUES ('rt-legacy', 'device_legacy', 'claude', 'Legacy Runtime', '{}', '{}', 'hard', 'online')`)
	exec(`INSERT INTO bean_v2_skills
		(skill_id, name, description, skill_md, files_json, content_sha256, created_by)
		VALUES ('skill-a', 'A', '', '# A', '{}', repeat('d', 64), 'owner'),
		       ('skill-b', 'B', '', '# B', '{}', repeat('e', 64), 'owner')`)
	exec(`INSERT INTO bean_v2_agents
		(agent_id, display_name, scope, project_id, runtime_id, model, reasoning_effort, system_prompt,
		 config_sha256, created_by)
		VALUES ('agent-a', 'Agent A', 'project', NULL, 'rt-legacy', 'model', 'high', '', repeat('f', 64), 'owner')`)
	exec(`INSERT INTO bean_v2_agent_skills(agent_id, skill_id, position) VALUES ('agent-a', 'skill-a', 0)`)
	exec(`INSERT INTO bean_v2_issue_sessions
		(project_id, issue_id, agent_id, runtime_id, native_session_id, config_sha256)
		VALUES ('proj_legacy', 'issue-legacy', 'agent-a', 'rt-legacy', 'session-1', repeat('f', 64))`)

	_, err = conn.Exec(ctx, `INSERT INTO bean_v2_agents
		(agent_id, display_name, runtime_id, model, config_sha256, read_only, allow_dispatch_subissues, created_by)
		VALUES ('agent-bad', 'Bad', 'rt-legacy', 'model', repeat('f', 64), true, true, 'owner')`)
	expectMigrationPGError(t, err, "23514")

	_, err = conn.Exec(ctx, `INSERT INTO bean_v2_agent_skills(agent_id, skill_id, position)
		VALUES ('agent-a', 'skill-b', 0)`)
	expectMigrationPGError(t, err, "23505")

	_, err = conn.Exec(ctx, `DELETE FROM bean_v2_skills WHERE skill_id='skill-a'`)
	expectMigrationPGError(t, err, "23001")

	_, err = conn.Exec(ctx, `INSERT INTO bean_v2_issue_sessions
		(project_id, issue_id, agent_id, runtime_id, native_session_id, config_sha256)
		VALUES ('proj_wrong', 'issue-missing', 'agent-a', 'rt-legacy', 'session-2', repeat('f', 64))`)
	expectMigrationPGError(t, err, "23503")

	_, err = conn.Exec(ctx, `UPDATE bean_v2_issues SET assigned_agent_id='agent-a', reviewer_agent_id='agent-a'
		WHERE issue_id='issue-legacy'`)
	expectMigrationPGError(t, err, "23514")

	_, err = conn.Exec(ctx, `INSERT INTO bean_v2_issues
		(issue_id, project_id, plan_revision, issue_key, title, role, write_paths, checks_json, status,
		 approval_mode, write_scope)
		VALUES ('issue-bad-scope', 'proj_legacy', 1, 'scope', 'Bad scope', 'developer', '{}', '[]', 'pending',
			'strict', 'repo_worktree')`)
	expectMigrationPGError(t, err, "23514")

	// Plan kind split keeps one approved formal plan per project while allowing
	// multiple concurrent quick plans.
	exec(`UPDATE bean_v2_plans SET status='approved', approved_by='owner', approved_at=now()
		WHERE project_id='proj_legacy' AND revision=1`)
	_, err = conn.Exec(ctx, `INSERT INTO bean_v2_plans
		(project_id, revision, digest, spec_json, status, created_by, approved_by, approved_at)
		VALUES ('proj_legacy', 2, repeat('1', 64), '{}', 'approved', 'main', 'owner', now())`)
	expectMigrationPGError(t, err, "23505")
	exec(`INSERT INTO bean_v2_plans
		(project_id, revision, digest, spec_json, status, created_by, approved_by, approved_at,
		 plan_kind, quick_idempotency_key, quick_payload_sha256)
		VALUES ('proj_legacy', 3, repeat('2', 64), '{}', 'approved', 'main', 'owner', now(),
		 'quick', 'quick-1', repeat('3', 64))`)
	exec(`INSERT INTO bean_v2_plans
		(project_id, revision, digest, spec_json, status, created_by, approved_by, approved_at,
		 plan_kind, quick_idempotency_key, quick_payload_sha256)
		VALUES ('proj_legacy', 4, repeat('4', 64), '{}', 'approved', 'main', 'owner', now(),
		 'quick', 'quick-2', repeat('5', 64))`)
	_, err = conn.Exec(ctx, `INSERT INTO bean_v2_plans
		(project_id, revision, digest, spec_json, status, created_by, approved_by, approved_at,
		 plan_kind, quick_idempotency_key, quick_payload_sha256)
		VALUES ('proj_legacy', 5, repeat('6', 64), '{}', 'approved', 'main', 'owner', now(),
		 'quick', 'quick-1', repeat('7', 64))`)
	expectMigrationPGError(t, err, "23505")
	_, err = conn.Exec(ctx, `INSERT INTO bean_v2_plans
		(project_id, revision, digest, spec_json, status, created_by, approved_by, approved_at, quick_idempotency_key)
		VALUES ('proj_legacy', 6, repeat('8', 64), '{}', 'draft', 'main', NULL, NULL, 'formal-bad')`)
	expectMigrationPGError(t, err, "23514")

	// Plan-level approval_required items require a plan revision and null issue.
	exec(`INSERT INTO inbox_items(project_id, issue_id, kind, dedupe_key, title, summary, plan_revision)
		VALUES ('proj_legacy', NULL, 'approval_required', 'plan:proj_legacy:1', 'Plan approval', '', 1)`)
	_, err = conn.Exec(ctx, `INSERT INTO inbox_items(project_id, issue_id, kind, dedupe_key, title, summary, plan_revision)
		VALUES ('proj_legacy', 'issue-legacy', 'run_failed', 'bad:item', 'Bad', '', 1)`)
	expectMigrationPGError(t, err, "23514")
	_, err = conn.Exec(ctx, `INSERT INTO inbox_items(project_id, issue_id, kind, dedupe_key, title, summary, plan_revision)
		VALUES ('proj_legacy', 'issue-legacy', 'approval_required', 'bad:both', 'Bad', '', 1)`)
	expectMigrationPGError(t, err, "23514")
}
