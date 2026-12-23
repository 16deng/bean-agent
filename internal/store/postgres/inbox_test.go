package postgres

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/16deng/bean-agent/internal/domain"
)

func seedInboxProjectIssue(t *testing.T, s *Store) string {
	t.Helper()
	spec := workflowPlanFixture()
	spec.Issues = []domain.WorkflowIssueSpec{{
		IssueKey: "root", Title: "Root task", Role: "developer",
		WritePaths: []string{"src/a.go"}, ChecksResolved: domain.WorkflowChecks{},
	}}
	plan := approveWorkflowPlanFixture(t, s, draftWorkflowPlanFixture(t, s, workflowProject, spec))
	var issueID string
	if err := s.Pool.QueryRow(t.Context(), `SELECT issue_id FROM bean_v2_issues
		WHERE project_id=$1 AND plan_revision=$2 AND issue_key='root'`, workflowProject, plan.Revision).Scan(&issueID); err != nil {
		t.Fatal(err)
	}
	return issueID
}

func TestInboxCreateDedupeResolveAndSnooze(t *testing.T) {
	s := newWorkflowPlanStore(t)
	ctx := t.Context()
	issueID := seedInboxProjectIssue(t, s)
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)

	if _, _, err := s.CreateInboxItem(ctx, "worker", workflowProject, domain.InboxCreateRequest{
		IssueID: issueID, Kind: domain.InboxKindAwaitingAccept, DedupeKey: "accept:a", Title: "x",
	}, now); !errors.Is(err, domain.Denied) {
		t.Fatalf("worker actor err = %v", err)
	}
	req := domain.InboxCreateRequest{
		IssueID: issueID, Kind: domain.InboxKindAwaitingAccept, DedupeKey: "accept:" + issueID + ":delivery_1",
		Title: "Ready to accept: root", Summary: "Delivery passed checks",
	}
	created, isNew, err := s.CreateInboxItem(ctx, "main", workflowProject, req, now)
	if err != nil || !isNew || created.ID < 1 || created.Status != domain.InboxStatusOpen {
		t.Fatalf("create inbox item = %+v new=%v err=%v", created, isNew, err)
	}
	dup, isNew, err := s.CreateInboxItem(ctx, "owner", workflowProject, req, now.Add(time.Minute))
	if err != nil || isNew || dup.ID != created.ID {
		t.Fatalf("dedupe inbox item = %+v new=%v err=%v", dup, isNew, err)
	}

	// Active dedupe is global; resolved rows allow a new item with the same key.
	resolved, err := s.ResolveInboxItem(ctx, "owner", workflowProject, created.ID, domain.InboxResolveRequest{Note: "accepted manually"}, now.Add(2*time.Minute))
	if err != nil || resolved.Status != domain.InboxStatusResolved || resolved.ResolvedAt == nil || resolved.ResolutionNote != "accepted manually" {
		t.Fatalf("resolve inbox item = %+v err=%v", resolved, err)
	}
	if _, err := s.ResolveInboxItem(ctx, "owner", workflowProject, created.ID, domain.InboxResolveRequest{}, now.Add(3*time.Minute)); !errors.Is(err, domain.WrongState) {
		t.Fatalf("double resolve err = %v", err)
	}
	if _, err := s.SnoozeInboxItem(ctx, "owner", workflowProject, created.ID, domain.InboxSnoozeRequest{Until: now.Add(time.Hour)}, now); !errors.Is(err, domain.WrongState) {
		t.Fatalf("snooze resolved err = %v", err)
	}
	recreated, isNew, err := s.CreateInboxItem(ctx, "owner", workflowProject, req, now.Add(3*time.Minute))
	if err != nil || !isNew || recreated.ID == created.ID || recreated.Status != domain.InboxStatusOpen {
		t.Fatalf("recreate after resolve = %+v new=%v err=%v", recreated, isNew, err)
	}

	snoozed, err := s.SnoozeInboxItem(ctx, "owner", workflowProject, recreated.ID, domain.InboxSnoozeRequest{Until: now.Add(time.Hour)}, now.Add(4*time.Minute))
	if err != nil || snoozed.Status != domain.InboxStatusSnoozed || snoozed.SnoozedUntil == nil || !snoozed.SnoozedUntil.Equal(now.Add(time.Hour)) {
		t.Fatalf("snooze item = %+v err=%v", snoozed, err)
	}
	if _, err := s.SnoozeInboxItem(ctx, "owner", workflowProject, recreated.ID, domain.InboxSnoozeRequest{Until: now}, now.Add(5*time.Minute)); !errors.Is(err, domain.Invalid) {
		t.Fatalf("past snooze err = %v", err)
	}
	items, err := s.ListInboxItems(ctx, "owner", workflowProject, now.Add(5*time.Minute), 100)
	if err != nil || len(items) != 1 || items[0].Status != domain.InboxStatusSnoozed {
		t.Fatalf("list snoozed = %+v err=%v", items, err)
	}
	// Expired snoozes reopen automatically when listed.
	items, err = s.ListInboxItems(ctx, "owner", workflowProject, now.Add(2*time.Hour), 100)
	if err != nil || len(items) != 1 || items[0].Status != domain.InboxStatusOpen || items[0].SnoozedUntil != nil {
		t.Fatalf("expired list = %+v err=%v", items, err)
	}

	// Smart Snooze: a qualifying event wakes snoozed items for the issue.
	if _, err := s.SnoozeInboxItem(ctx, "owner", workflowProject, recreated.ID, domain.InboxSnoozeRequest{Until: now.Add(3 * time.Hour)}, now.Add(6*time.Minute)); err != nil {
		t.Fatal(err)
	}
	woken, err := s.WakeInboxForIssue(ctx, "owner", workflowProject, domain.InboxWakeRequest{
		IssueID: issueID, Reason: "mention",
	}, now.Add(7*time.Minute))
	if err != nil || len(woken) != 1 || woken[0].ID != recreated.ID || woken[0].Status != domain.InboxStatusOpen || woken[0].SnoozedUntil != nil {
		t.Fatalf("woken = %+v err=%v", woken, err)
	}

	// Whitelist and scope checks.
	if _, _, err := s.CreateInboxItem(ctx, "owner", workflowProject, domain.InboxCreateRequest{
		IssueID: issueID, Kind: "progress", DedupeKey: "noise:1", Title: "noise",
	}, now); !errors.Is(err, domain.Invalid) {
		t.Fatalf("non-whitelist kind err = %v", err)
	}
	if _, _, err := s.CreateInboxItem(ctx, "owner", workflowProject, domain.InboxCreateRequest{
		IssueID: "issue_missing", Kind: domain.InboxKindRunFailed, DedupeKey: "run_fail:missing", Title: "x",
	}, now); !errors.Is(err, domain.Missing) {
		t.Fatalf("missing issue err = %v", err)
	}
	if _, err := s.ListInboxItems(ctx, "owner", "proj_missing_inbox", now, 10); !errors.Is(err, domain.Missing) {
		t.Fatalf("missing project list err = %v", err)
	}
}

func TestWorkflowTransitionsCreateAndWakeInboxInSameTransaction(t *testing.T) {
	s := newWorkflowPlanStore(t)
	ctx := t.Context()
	spec := workflowPlanFixture()
	spec.Reviewer = ""
	completion, device := seedWorkflowCompletion(t, s, spec)
	validate := func(string, []string, string) error { return nil }
	now := time.Now().UTC()

	// Snoozed item on the issue must wake on run failure in the same transaction.
	item, _, err := s.CreateInboxItem(ctx, "owner", workflowProject, domain.InboxCreateRequest{
		IssueID: completion.IssueID, Kind: domain.InboxKindAgentBlocked,
		DedupeKey: "blocked:seed:1", Title: "Agent blocked: z-root",
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SnoozeInboxItem(ctx, "owner", workflowProject, item.ID,
		domain.InboxSnoozeRequest{Until: now.Add(time.Hour)}, now); err != nil {
		t.Fatal(err)
	}
	failing := completion
	failing.Checks = []domain.WorkflowCheckResult{{Argv: []string{"go", "test", "./src"}, Exit: 1, Output: "fail"}}
	if _, err := s.CompleteWorkflowExecute(ctx, device.Ticket, failing, validate); err != nil {
		t.Fatalf("failing completion: %v", err)
	}
	var status string
	if err := s.Pool.QueryRow(ctx, `SELECT status FROM inbox_items WHERE id=$1`, item.ID).Scan(&status); err != nil || status != domain.InboxStatusOpen {
		t.Fatalf("run failure did not wake snoozed inbox item: status=%q err=%v", status, err)
	}
	var kind, dedupe string
	if err := s.Pool.QueryRow(ctx, `SELECT kind, dedupe_key FROM inbox_items WHERE dedupe_key=$1`,
		"run_fail:"+completion.RunID).Scan(&kind, &dedupe); err != nil || kind != domain.InboxKindRunFailed {
		t.Fatalf("run failure inbox item row: kind=%q dedupe=%q err=%v", kind, dedupe, err)
	}
	// Replaying the same completion must not duplicate the deduped item.
	if _, err := s.CompleteWorkflowExecute(ctx, device.Ticket, failing, validate); err != nil {
		t.Fatalf("failing completion replay: %v", err)
	}
	if n := workflowPlanCount(t, s, `SELECT count(*) FROM inbox_items WHERE kind='run_failed'`); n != 1 {
		t.Fatalf("replay created %d run_failed items", n)
	}
}

func TestWorkflowCompletionAwaitingAcceptCreatesInboxItem(t *testing.T) {
	s := newWorkflowPlanStore(t)
	ctx := t.Context()
	spec := workflowPlanFixture()
	spec.Reviewer = ""
	completion, device := seedWorkflowCompletion(t, s, spec)
	if _, err := s.CompleteWorkflowExecute(ctx, device.Ticket, completion, func(string, []string, string) error { return nil }); err != nil {
		t.Fatalf("completion: %v", err)
	}
	deliveryID, _ := completion.EvidenceIDs()
	var kind, title string
	if err := s.Pool.QueryRow(ctx, `SELECT kind, title FROM inbox_items WHERE dedupe_key=$1`,
		"accept:"+completion.IssueID+":"+deliveryID).Scan(&kind, &title); err != nil ||
		kind != domain.InboxKindAwaitingAccept || !strings.HasPrefix(title, "Ready to accept:") {
		t.Fatalf("awaiting_accept inbox item kind=%q title=%q err=%v", kind, title, err)
	}
}
