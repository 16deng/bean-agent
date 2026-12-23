package main

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

func TestInboxHTTPLifecycle(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	const project = "proj_inbox_http"
	owner := client.Client{Addr: f.addr, Token: f.owner}
	main := client.Client{Addr: f.addr, Token: f.main}
	head := strings.Repeat("a", 40)
	if _, err := owner.RegisterProject(ctx, domain.ProjectRegistration{
		ProjectID: project, Name: "inbox test", InitialCommit: head,
	}); err != nil {
		t.Fatal(err)
	}
	spec := domain.WorkflowPlanSpec{
		Goal: "Inbox fixture", BaseCommit: head, Acceptor: "owner", ChecksResolved: domain.WorkflowChecks{},
		Issues: []domain.WorkflowIssueSpec{{
			IssueKey: "root", Title: "Root task", Role: "developer",
			WritePaths: []string{"src/a.go"}, ChecksResolved: domain.WorkflowChecks{},
		}},
	}
	plan, err := owner.DraftWorkflowPlan(ctx, project, spec)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := owner.ApproveWorkflowPlan(ctx, project, plan.Revision, plan.Digest); err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(ctx, f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var issueID string
	if err := conn.QueryRow(ctx, `SELECT issue_id FROM bean_v2_issues WHERE project_id=$1 AND plan_revision=$2 AND issue_key='root'`,
		project, plan.Revision).Scan(&issueID); err != nil {
		t.Fatal(err)
	}

	req := domain.InboxCreateRequest{
		IssueID: issueID, Kind: domain.InboxKindAwaitingAccept,
		DedupeKey: "accept:" + issueID + ":delivery_http", Title: "Ready to accept: root", Summary: "HTTP fixture",
	}
	created, err := owner.CreateInboxItem(ctx, project, req)
	if err != nil || !created.Created || created.Item.ID < 1 || created.Item.Status != domain.InboxStatusOpen {
		t.Fatalf("create inbox item = %+v err=%v", created, err)
	}
	dup, err := main.CreateInboxItem(ctx, project, req)
	if err != nil || dup.Created || dup.Item.ID != created.Item.ID {
		t.Fatalf("dedupe inbox item = %+v err=%v", dup, err)
	}
	items, err := owner.ListInboxItems(ctx, project)
	if err != nil || len(items) != 1 || items[0].ID != created.Item.ID {
		t.Fatalf("list inbox = %+v err=%v", items, err)
	}

	until := time.Now().UTC().Add(time.Hour)
	snoozed, err := owner.SnoozeInboxItem(ctx, project, created.Item.ID, until)
	if err != nil || snoozed.Status != domain.InboxStatusSnoozed || snoozed.SnoozedUntil == nil {
		t.Fatalf("snooze inbox = %+v err=%v", snoozed, err)
	}
	woken, err := owner.WakeInboxForIssue(ctx, project, domain.InboxWakeRequest{IssueID: issueID, Reason: "reassigned"})
	if err != nil || len(woken) != 1 || woken[0].Status != domain.InboxStatusOpen || woken[0].SnoozedUntil != nil {
		t.Fatalf("wake inbox = %+v err=%v", woken, err)
	}
	resolved, err := main.ResolveInboxItem(ctx, project, created.Item.ID, "handled by owner")
	if err != nil || resolved.Status != domain.InboxStatusResolved || resolved.ResolvedAt == nil || resolved.ResolutionNote != "handled by owner" {
		t.Fatalf("resolve inbox = %+v err=%v", resolved, err)
	}
	if _, err := owner.ResolveInboxItem(ctx, project, created.Item.ID, "again"); !errors.Is(err, domain.WrongState) {
		t.Fatalf("double resolve err = %v", err)
	}
	if _, err := owner.CreateInboxItem(ctx, project, domain.InboxCreateRequest{
		IssueID: "issue_missing", Kind: domain.InboxKindRunFailed, DedupeKey: "run_fail:missing", Title: "Missing",
	}); !errors.Is(err, domain.Missing) {
		t.Fatalf("missing issue err = %v", err)
	}
	if _, err := owner.ListInboxItems(ctx, "proj_missing_inbox"); !errors.Is(err, domain.Missing) {
		t.Fatalf("missing project list err = %v", err)
	}
}
