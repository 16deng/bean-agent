package domain

import (
	"testing"
	"time"
)

func inboxItemFixture() InboxItem {
	now := time.Date(2026, 12, 23, 11, 0, 0, 0, time.UTC)
	return InboxItem{
		ID: 1, ProjectID: "fixture-project", IssueID: "issue_" + "a" + "123", Kind: InboxKindAwaitingAccept,
		DedupeKey: "accept:issue_a:delivery_1", Title: "Ready to accept", Summary: "Delivery ready",
		Status: InboxStatusOpen, CreatedAt: now, UpdatedAt: now,
	}
}

func TestInboxItemKindsAndValidation(t *testing.T) {
	for _, kind := range []string{
		InboxKindApprovalRequired, InboxKindAgentBlocked, InboxKindAwaitingAccept,
		InboxKindReviewFailed, InboxKindRunFailed, InboxKindPRAttention,
	} {
		if !ValidInboxKind(kind) {
			t.Fatalf("whitelisted kind %q rejected", kind)
		}
		req := InboxCreateRequest{IssueID: "issue_abc", Kind: kind, DedupeKey: "key:" + kind, Title: "Decision"}
		if err := req.Validate(); err != nil {
			t.Fatalf("valid create %q rejected: %v", kind, err)
		}
	}
	for _, kind := range []string{"chat", "progress", "steered", ""} {
		if ValidInboxKind(kind) {
			t.Fatalf("non-whitelisted kind %q accepted", kind)
		}
	}
	item := inboxItemFixture()
	if err := item.Validate(item.ProjectID); err != nil {
		t.Fatalf("valid inbox item rejected: %v", err)
	}
	snoozed := item
	until := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	snoozed.Status, snoozed.SnoozedUntil = InboxStatusSnoozed, &until
	if err := snoozed.Validate(snoozed.ProjectID); err != nil {
		t.Fatalf("valid snoozed item rejected: %v", err)
	}
	badSnooze := snoozed
	badSnooze.SnoozedUntil = nil
	if badSnooze.Validate(badSnooze.ProjectID) == nil {
		t.Fatal("snoozed item without deadline accepted")
	}
	resolvedAt := item.CreatedAt.Add(time.Minute)
	resolved := item
	resolved.Status, resolved.ResolvedAt, resolved.ResolutionNote = InboxStatusResolved, &resolvedAt, "handled"
	if err := resolved.Validate(resolved.ProjectID); err != nil {
		t.Fatalf("valid resolved item rejected: %v", err)
	}
	bad := item
	bad.Kind = "progress"
	if bad.Validate(bad.ProjectID) == nil {
		t.Fatal("unknown kind item accepted")
	}
	bad = item
	bad.Summary = string(make([]byte, MaxInboxSummaryBytes+1))
	if bad.Validate(bad.ProjectID) == nil {
		t.Fatal("oversized summary accepted")
	}
}

func TestInboxSnoozeAndWakeRequests(t *testing.T) {
	now := time.Date(2026, 12, 23, 11, 0, 0, 0, time.UTC)
	if err := (InboxSnoozeRequest{Until: now.Add(time.Hour)}).Validate(now); err != nil {
		t.Fatal(err)
	}
	for _, until := range []time.Time{{}, now, now.Add(-time.Minute), now.Add(MaxInboxSnoozeWindow + time.Second)} {
		if (InboxSnoozeRequest{Until: until}).Validate(now) == nil {
			t.Fatalf("invalid snooze deadline %v accepted", until)
		}
	}
	for _, reason := range []string{"run_failed", "mention", "reassigned", "upstream_completed"} {
		if err := (InboxWakeRequest{IssueID: "issue_abc", Reason: reason}).Validate(); err != nil {
			t.Fatalf("valid wake reason %q rejected", reason)
		}
	}
	if (InboxWakeRequest{IssueID: "issue_abc", Reason: "noise"}).Validate() == nil {
		t.Fatal("unknown wake reason accepted")
	}
}
