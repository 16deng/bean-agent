package postgres

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const workflowProject, otherWorkflowProject = "proj_left", "proj_right"

func newWorkflowPlanStore(t *testing.T) *Store {
	t.Helper()
	conn := newMigrationConn(t)
	if err := runMigrationFiles(t.Context(), conn, migrations); err != nil {
		t.Fatal(err)
	}
	var schema string
	if err := conn.QueryRow(t.Context(), `SELECT current_schema()`).Scan(&schema); err != nil {
		t.Fatal(err)
	}
	config, err := pgxpool.ParseConfig(os.Getenv("BEAN_TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal("invalid PostgreSQL fixture DSN")
	}
	config.ConnConfig.RuntimeParams["search_path"] = schema
	config.ConnConfig.RuntimeParams["application_name"] = schema
	pool, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	store := &Store{Pool: pool}
	for _, project := range []string{workflowProject, otherWorkflowProject} {
		_, err := store.RegisterProject(t.Context(), "owner", domain.ProjectRegistration{
			ProjectID: project, Name: project, InitialCommit: strings.Repeat("a", 40),
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return store
}

func workflowPlanFixture() domain.WorkflowPlanSpec {
	return domain.WorkflowPlanSpec{
		Goal: "Update the sample project", BaseCommit: strings.Repeat("a", 40),
		Acceptor: "owner", Reviewer: "reviewer", ChecksResolved: [][]string{{"go", "test", "./..."}},
		Issues: []domain.WorkflowIssueSpec{
			{IssueKey: "z-root", Title: "Prepare changes", Role: "developer", WritePaths: []string{"src/code.go"}, ChecksResolved: [][]string{{"go", "test", "./src"}}},
			{IssueKey: "a-display", ParentIssueKey: "z-root", Title: "Write docs", Role: "writer", WritePaths: []string{"docs/readme.md"}},
			{IssueKey: "b-dependent", ParentIssueKey: "z-root", Title: "Update sample", Role: "developer", DependsOn: []string{"z-root"}, WritePaths: []string{"src/sample.go"}},
		},
	}
}

func draftWorkflowPlanFixture(t *testing.T, s *Store, project string, spec domain.WorkflowPlanSpec) domain.WorkflowPlan {
	t.Helper()
	plan, err := s.DraftWorkflowPlan(t.Context(), "main", project, spec)
	if err != nil {
		t.Fatal(err)
	}
	return plan
}

func approveWorkflowPlanFixture(t *testing.T, s *Store, plan domain.WorkflowPlan) domain.WorkflowPlan {
	t.Helper()
	approved, err := s.ApproveWorkflowPlan(t.Context(), "owner", plan.ProjectID, plan.Revision, plan.Digest)
	if err != nil {
		t.Fatal(err)
	}
	if approved.Status != "approved" || approved.ApprovedBy == nil || *approved.ApprovedBy != "owner" || approved.ApprovedAt == nil {
		t.Fatalf("invalid approval receipt: %+v", approved)
	}
	return approved
}

func workflowPlanCount(t *testing.T, s *Store, query string, args ...any) int {
	t.Helper()
	var count int
	if err := s.Pool.QueryRow(t.Context(), query, args...).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func TestWorkflowPlanDraftSerializesMainHandoff(t *testing.T) {
	s := newWorkflowPlanStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	bootstrap := domain.Hash([]byte("fixture bootstrap credential"))
	next := domain.Hash([]byte("fixture replacement credential"))
	oldMain := WithMainCredential(ctx, bootstrap, bootstrap)
	spec := workflowPlanFixture()

	// Leave SELECT available but hold the INSERT after the draft's credential check.
	blocker, err := s.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Rollback(context.Background())
	if _, err := blocker.Exec(ctx, "LOCK TABLE bean_v2_plans IN SHARE MODE"); err != nil {
		t.Fatal(err)
	}
	waitForLock := func(query, description string, early <-chan error) {
		t.Helper()
		tick := time.NewTicker(10 * time.Millisecond)
		defer tick.Stop()
		for {
			var waiting bool
			if err := s.Pool.QueryRow(ctx, query).Scan(&waiting); err != nil {
				t.Fatalf("wait for %s: %v", description, err)
			}
			if waiting {
				return
			}
			select {
			case err := <-early:
				t.Fatalf("%s finished before waiting for the lock: %v", description, err)
			case <-ctx.Done():
				t.Fatalf("wait for %s: %v", description, ctx.Err())
			case <-tick.C:
			}
		}
	}
	drafted := make(chan error, 1)
	go func() {
		_, err := s.DraftWorkflowPlan(oldMain, "main", workflowProject, spec)
		drafted <- err
	}()
	waitForLock(`SELECT EXISTS (SELECT 1 FROM pg_locks WHERE locktype='relation'
		AND relation='bean_v2_plans'::regclass AND mode='RowExclusiveLock' AND NOT granted)`, "draft INSERT", drafted)

	handedOff := make(chan error, 1)
	go func() {
		_, err := s.ReplaceMain(ctx, "owner", bootstrap, domain.MainHandoff{ExpectedEpoch: 1, Name: "next-main", Digest: next})
		handedOff <- err
	}()
	waitForLock(`SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE application_name=current_schema()::text
		AND query='SELECT id FROM bean_thread FOR UPDATE' AND wait_event_type='Lock')`, "main handoff", handedOff)
	if err := blocker.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	for _, operation := range []struct {
		name string
		done <-chan error
	}{{"draft", drafted}, {"main handoff", handedOff}} {
		select {
		case err := <-operation.done:
			if err != nil {
				t.Fatalf("%s: %v", operation.name, err)
			}
		case <-ctx.Done():
			t.Fatalf("%s: %v", operation.name, ctx.Err())
		}
	}
	if _, err := s.DraftWorkflowPlan(oldMain, "main", workflowProject, spec); err != domain.Denied {
		t.Fatalf("old credential drafted after the handoff: %v", err)
	}
	if count := workflowPlanCount(t, s, "SELECT count(*) FROM bean_v2_plans WHERE project_id=$1", workflowProject); count != 1 {
		t.Fatalf("expected only the draft serialized before handoff, got %d plans", count)
	}
}

func TestWorkflowPlanApprovalScopesAndHistory(t *testing.T) {
	s := newWorkflowPlanStore(t)
	ctx := t.Context()
	spec := workflowPlanFixture()
	_, err := s.DraftWorkflowPlan(ctx, "worker", workflowProject, spec)
	if err != domain.Denied {
		t.Fatalf("worker draft: %v", err)
	}
	_, err = s.DraftWorkflowPlan(ctx, "owner", "proj_missing", spec)
	if err != domain.Missing {
		t.Fatalf("unregistered project draft: %v", err)
	}
	_, err = s.DraftWorkflowPlan(ctx, "owner", workflowProject, domain.WorkflowPlanSpec{})
	if err != domain.Invalid {
		t.Fatalf("invalid draft: %v", err)
	}
	older, err := s.DraftWorkflowPlan(ctx, "owner", workflowProject, spec)
	if err != nil || older.Revision != 1 || older.CreatedBy != "owner" {
		t.Fatalf("owner draft: %+v (%v)", older, err)
	}
	selected := draftWorkflowPlanFixture(t, s, workflowProject, spec)
	newer := draftWorkflowPlanFixture(t, s, workflowProject, spec)
	other := draftWorkflowPlanFixture(t, s, otherWorkflowProject, spec)
	if selected.Revision != 2 || newer.Revision != 3 || other.Revision != 1 || selected.Status != "draft" || selected.CreatedBy != "main" {
		t.Fatalf("unexpected project revisions %d, %d, %d", selected.Revision, newer.Revision, other.Revision)
	}
	read, err := s.WorkflowPlan(ctx, "main", workflowProject, selected.Revision)
	if err != nil || !reflect.DeepEqual(read, selected) {
		t.Fatalf("read exact draft: %+v (%v)", read, err)
	}
	_, err = s.WorkflowPlan(ctx, "worker", workflowProject, selected.Revision)
	if err != domain.Denied {
		t.Fatalf("worker read: %v", err)
	}
	staleMain := WithMainCredential(ctx, strings.Repeat("a", 64), strings.Repeat("b", 64))
	_, err = s.WorkflowPlan(staleMain, "main", workflowProject, selected.Revision)
	if err != domain.Denied {
		t.Fatalf("stale main read: %v", err)
	}
	for _, revision := range []int{selected.Revision, newer.Revision + 1} {
		got, err := s.WorkflowPlan(staleMain, "owner", workflowProject, revision)
		if err != domain.Denied || !reflect.DeepEqual(got, domain.WorkflowPlan{}) {
			t.Fatalf("owner read with stale main context: revision=%d err=%v", revision, err)
		}
	}
	_, err = s.DraftWorkflowPlan(staleMain, "main", workflowProject, spec)
	if err != domain.Denied {
		t.Fatalf("stale main draft: %v", err)
	}
	for _, tc := range []struct {
		name, actor, project, digest string
		revision                     int
		want                         domain.Fault
	}{
		{"main cannot approve", "main", workflowProject, selected.Digest, selected.Revision, domain.Denied},
		{"worker cannot approve", "worker", workflowProject, selected.Digest, selected.Revision, domain.Denied},
		{"missing revision", "owner", workflowProject, selected.Digest, 0, domain.Invalid},
		{"missing digest", "owner", workflowProject, "", selected.Revision, domain.Invalid},
		{"wrong project", "owner", otherWorkflowProject, selected.Digest, selected.Revision, domain.Missing},
		{"wrong digest", "owner", workflowProject, strings.Repeat("f", 64), selected.Revision, domain.Stale},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := s.ApproveWorkflowPlan(t.Context(), tc.actor, tc.project, tc.revision, tc.digest)
			if err != tc.want {
				t.Fatalf("approval: %v, want %v", err, tc.want)
			}
		})
	}
	if count := workflowPlanCount(t, s, `SELECT count(*) FROM bean_v2_issues`); count != 0 {
		t.Fatalf("drafts and refused approvals materialized %d issues", count)
	}
	approved := approveWorkflowPlanFixture(t, s, selected)
	if missing, err := s.WorkflowPlan(ctx, "owner", workflowProject, newer.Revision+1); err != domain.Missing || !reflect.DeepEqual(missing, domain.WorkflowPlan{}) {
		t.Fatalf("owner read of absent version: %v", err)
	}
	if got, err := s.WorkflowPlan(ctx, "owner", workflowProject, selected.Revision); err != nil || !reflect.DeepEqual(got, approved) {
		t.Fatalf("owner read after missing version: %+v (%v)", got, err)
	}
	if replay := approveWorkflowPlanFixture(t, s, selected); !reflect.DeepEqual(approved, replay) {
		t.Fatalf("approval replay changed its receipt: %+v vs %+v", approved, replay)
	}
	for _, want := range approved.Spec.Issues {
		var got domain.WorkflowIssueSpec
		var status string
		err := s.Pool.QueryRow(ctx, `SELECT issue_key, COALESCE(parent_issue_key,''), title, role, depends_on, write_paths,
			checks_json, knowledge_manifest, status FROM bean_v2_issues WHERE project_id=$1 AND plan_revision=$2 AND issue_key=$3`,
			workflowProject, selected.Revision, want.IssueKey).Scan(&got.IssueKey, &got.ParentIssueKey, &got.Title, &got.Role,
			&got.DependsOn, &got.WritePaths, &got.ChecksResolved, &got.KnowledgeManifest, &status)
		wantStatus := "ready"
		if len(want.DependsOn) > 0 {
			wantStatus = "pending"
		}
		if err != nil || status != wantStatus || !reflect.DeepEqual(got, want) {
			t.Fatalf("issue %s materialization: %+v (%v) (%s)", want.IssueKey, got, err, status)
		}
	}
	_, err = s.ApproveWorkflowPlan(ctx, "owner", workflowProject, older.Revision, older.Digest)
	if err != domain.Stale {
		t.Fatalf("approval would roll back to older draft: %v", err)
	}
	approveWorkflowPlanFixture(t, s, newer)
	approveWorkflowPlanFixture(t, s, other)
	_, err = s.ApproveWorkflowPlan(ctx, "owner", workflowProject, selected.Revision, selected.Digest)
	if err != domain.Stale {
		t.Fatalf("superseded plan replay: %v", err)
	}
	previous, err := s.WorkflowPlan(ctx, "owner", workflowProject, selected.Revision)
	if err != nil || previous.Status != "superseded" || previous.ApprovedAt == nil || !previous.ApprovedAt.Equal(*approved.ApprovedAt) {
		t.Fatalf("superseded receipt: %+v (%v)", previous, err)
	}
	if count := workflowPlanCount(t, s, `SELECT count(*) FROM bean_v2_issues`); count != 3*len(spec.Issues) {
		t.Fatalf("expected one retained issue set per approval, got %d issues", count)
	}
	if count := workflowPlanCount(t, s, `SELECT count(*) FROM bean_v2_runs`); count != 0 {
		t.Fatalf("approval created %d runs", count)
	}
	if count := workflowPlanCount(t, s, `SELECT count(*) FROM bean_events`); count != 0 {
		t.Fatalf("plan activity changed %d legacy ledger events", count)
	}
}

func TestWorkflowPlanApprovalKnowledgeRollbackAndHistory(t *testing.T) {
	s := newWorkflowPlanStore(t)
	ctx := t.Context()
	old := approveWorkflowPlanFixture(t, s, draftWorkflowPlanFixture(t, s, workflowProject, workflowPlanFixture()))
	const firstBody = "Guide title\r\n\r\nApproved synopsis\r\n\r\nPrivate details"
	const secondBody = "Solo title"
	insertNote := func(project, alias string, version int, content, digest string) {
		t.Helper()
		_, err := s.Pool.Exec(ctx, `INSERT INTO bean_v2_notes (project_id, alias, version, content, sha256, source_json, created_by)
			VALUES ($1, $2, $3, $4, $5, '{}', 'owner')`, project, alias, version, content, digest)
		if err != nil {
			t.Fatal(err)
		}
	}
	first := domain.KnowledgeEntry{
		KnowledgeChoice: domain.KnowledgeChoice{ProjectMarkdownReceipt: domain.ProjectMarkdownReceipt{
			Alias: "guide", Version: 1, Digest: domain.Hash([]byte(firstBody)),
		}, Reason: "Use the published guide"},
		TitleHash: domain.Hash([]byte("Guide title\r\n")), SummaryHash: domain.Hash([]byte("Approved synopsis\r\n")),
	}
	second := domain.KnowledgeEntry{
		KnowledgeChoice: domain.KnowledgeChoice{ProjectMarkdownReceipt: domain.ProjectMarkdownReceipt{
			Alias: "reference", Version: 1, Digest: domain.Hash([]byte(secondBody)),
		}, Reason: "Check wording"},
		TitleHash: domain.Hash([]byte(secondBody)),
	}
	insertNote(workflowProject, first.Alias, first.Version, firstBody, first.Digest)
	insertNote(workflowProject, first.Alias, 2, "Unshared new guide", domain.Hash([]byte("Unshared new guide")))
	insertNote(otherWorkflowProject, second.Alias, second.Version, secondBody, second.Digest)
	insertNote(workflowProject, second.Alias, 2, "Stored bytes differ", second.Digest)
	makeDraft := func(entry domain.KnowledgeEntry) domain.WorkflowPlan {
		t.Helper()
		spec := workflowPlanFixture()
		spec.Issues[0].KnowledgeManifest = &domain.KnowledgeManifest{BudgetBytes: 1024, Entries: []domain.KnowledgeEntry{first, entry}}
		return draftWorkflowPlanFixture(t, s, workflowProject, spec)
	}
	assertRollback := func(plan domain.WorkflowPlan, want domain.Fault) {
		t.Helper()
		_, err := s.ApproveWorkflowPlan(ctx, "owner", workflowProject, plan.Revision, plan.Digest)
		if err != want {
			t.Fatalf("invalid note or frozen plan approval: %v, want %v", err, want)
		}
		if count := workflowPlanCount(t, s, `SELECT count(*) FROM bean_v2_shared_notes`); count != 0 {
			t.Fatalf("failed approval inserted %d shares", count)
		}
		if count := workflowPlanCount(t, s, `SELECT count(*) FROM bean_v2_issues WHERE plan_revision=$1`, plan.Revision); count != 0 {
			t.Fatalf("failed approval left %d new issues", count)
		}
		active, err := s.WorkflowPlan(ctx, "owner", old.ProjectID, old.Revision)
		if err != nil || !reflect.DeepEqual(active, old) {
			t.Fatalf("failed approval changed active plan: %+v (%v)", active, err)
		}
		var status string
		if err := s.Pool.QueryRow(ctx, `SELECT status FROM bean_v2_plans WHERE project_id=$1 AND revision=$2`, workflowProject, plan.Revision).Scan(&status); err != nil || status != "draft" {
			t.Fatalf("failed approval changed draft status to %q (%v)", status, err)
		}
	}
	assertRollback(makeDraft(second), domain.BadArtifact)
	wrongContent := second
	wrongContent.Version = 2
	assertRollback(makeDraft(wrongContent), domain.BadArtifact)
	insertNote(workflowProject, second.Alias, second.Version, secondBody, second.Digest)
	for _, tc := range []struct {
		name   string
		change func(*domain.KnowledgeEntry)
	}{
		{"wrong full hash", func(entry *domain.KnowledgeEntry) { entry.Digest = strings.Repeat("f", 64) }},
		{"wrong title hash", func(entry *domain.KnowledgeEntry) { entry.TitleHash = strings.Repeat("f", 64) }},
		{"unexpected summary hash", func(entry *domain.KnowledgeEntry) { entry.SummaryHash = strings.Repeat("f", 64) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			entry := second
			tc.change(&entry)
			assertRollback(makeDraft(entry), domain.BadArtifact)
		})
	}
	tampered := makeDraft(second)
	if _, err := s.Pool.Exec(ctx, `UPDATE bean_v2_plans SET spec_json=jsonb_set(spec_json,'{issues,0,checks_resolved,0,1}','"changed-argument"')
		WHERE project_id=$1 AND revision=$2`, workflowProject, tampered.Revision); err != nil {
		t.Fatal(err)
	}
	assertRollback(tampered, domain.BadArtifact)
	valid := makeDraft(second)
	if count := workflowPlanCount(t, s, `SELECT count(*) FROM bean_v2_shared_notes`); count != 0 {
		t.Fatalf("drafting added %d shared versions", count)
	}
	approved := approveWorkflowPlanFixture(t, s, valid)
	var stored domain.KnowledgeManifest
	if err := s.Pool.QueryRow(ctx, `SELECT knowledge_manifest FROM bean_v2_issues WHERE project_id=$1 AND plan_revision=$2 AND issue_key='z-root'`,
		workflowProject, approved.Revision).Scan(&stored); err != nil || !reflect.DeepEqual(stored.Entries, []domain.KnowledgeEntry{first, second}) || stored.BudgetBytes != 1024 {
		t.Fatalf("stored knowledge manifest: %+v (%v)", stored, err)
	}
	read, err := s.WorkflowPlan(ctx, "main", workflowProject, valid.Revision)
	if err != nil || !reflect.DeepEqual(read, approved) {
		t.Fatalf("main approval read: %+v (%v)", read, err)
	}
	wire, err := json.Marshal(read)
	if err != nil || strings.Contains(string(wire), "Private details") || strings.Contains(string(wire), "Approved synopsis") || strings.Contains(string(wire), "Solo title") {
		t.Fatalf("approval receipt exposed note text or could not be encoded: %v", err)
	}
	approveWorkflowPlanFixture(t, s, valid)
	approveWorkflowPlanFixture(t, s, draftWorkflowPlanFixture(t, s, workflowProject, workflowPlanFixture()))
	shared, err := s.Pool.Query(ctx, `SELECT alias, version, sha256 FROM bean_v2_shared_notes WHERE project_id=$1 ORDER BY alias`, workflowProject)
	if err != nil {
		t.Fatal(err)
	}
	selected, err := pgx.CollectRows(shared, pgx.RowToStructByPos[domain.ProjectMarkdownReceipt])
	if err != nil || !reflect.DeepEqual(selected, []domain.ProjectMarkdownReceipt{first.ProjectMarkdownReceipt, second.ProjectMarkdownReceipt}) {
		t.Fatalf("expected only exact historical note versions, got %+v (%v)", selected, err)
	}
}

func TestWorkflowPlanConcurrentDraftAndApproval(t *testing.T) {
	s := newWorkflowPlanStore(t)
	ctx := t.Context()
	spec := workflowPlanFixture()
	type result struct {
		revision int
		plan     domain.WorkflowPlan
		err      error
	}
	const concurrentDrafts = 12
	start := make(chan struct{})
	drafted := make(chan result, concurrentDrafts)
	for range concurrentDrafts {
		go func() {
			<-start
			plan, err := s.DraftWorkflowPlan(ctx, "main", workflowProject, spec)
			drafted <- result{plan: plan, err: err}
		}()
	}
	close(start)
	byRevision := make(map[int]domain.WorkflowPlan, concurrentDrafts)
	for range concurrentDrafts {
		res := <-drafted
		if res.err != nil {
			t.Fatal(res.err)
		}
		if _, exists := byRevision[res.plan.Revision]; exists {
			t.Fatalf("duplicate draft revision %d", res.plan.Revision)
		}
		byRevision[res.plan.Revision] = res.plan
	}
	for revision := 1; revision <= concurrentDrafts; revision++ {
		if byRevision[revision].Revision != revision {
			t.Fatalf("missing draft revision %d", revision)
		}
	}
	latest := byRevision[concurrentDrafts]
	older := byRevision[1]
	targets := []domain.WorkflowPlan{older, latest, latest, latest, latest, latest, latest}
	start = make(chan struct{})
	approved := make(chan result, len(targets))
	for _, target := range targets {
		go func() {
			<-start
			plan, err := s.ApproveWorkflowPlan(ctx, "owner", workflowProject, target.Revision, target.Digest)
			approved <- result{revision: target.Revision, plan: plan, err: err}
		}()
	}
	close(start)
	var receipt domain.WorkflowPlan
	sets := 1
	for range targets {
		res := <-approved
		if res.revision == older.Revision && res.err == domain.Stale {
			continue
		}
		if res.err != nil || res.plan.Status != "approved" || res.plan.ApprovedAt == nil {
			t.Fatalf("concurrent approval: %+v (%v)", res.plan, res.err)
		}
		if res.plan.Revision == older.Revision {
			sets++
			continue
		}
		if receipt.Revision != 0 && !reflect.DeepEqual(receipt, res.plan) {
			t.Fatalf("concurrent replays disagree: %+v and %+v", receipt, res.plan)
		}
		receipt = res.plan
	}
	active, err := s.WorkflowPlan(ctx, "owner", workflowProject, latest.Revision)
	if err != nil || !reflect.DeepEqual(receipt, active) || active.Revision != latest.Revision {
		t.Fatalf("latest approval receipt: %+v (%v)", active, err)
	}
	if count := workflowPlanCount(t, s, `SELECT count(*) FROM bean_v2_plans WHERE project_id=$1 AND status='approved'`, workflowProject); count != 1 {
		t.Fatalf("concurrent approvals left %d active plans", count)
	}
	if count := workflowPlanCount(t, s, `SELECT count(*) FROM bean_v2_issues WHERE project_id=$1`, workflowProject); count != sets*len(spec.Issues) {
		t.Fatalf("concurrent approvals left %d issues for %d approval transitions", count, sets)
	}
}
