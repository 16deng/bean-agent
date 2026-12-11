package workspace

import (
	"errors"
	"os"
	"strings"
	"testing"
)

func TestInboxPrioritizesOwnerActionsAndOpensExactReceipts(t *testing.T) {
	s := Store{Dir: t.TempDir()}
	c := Candidate{Plan: "plan-c", Ticket: "integration", Attempt: 1, Patch: []byte("+final C"),
		Tests: []TestResult{{Name: "unit", Output: "C passed"}}}
	if err := s.saveArtifact(1, c.Ticket, c.Attempt, "candidate", c); err != nil {
		t.Fatal(err)
	}
	delivery := Issue{Number: 1, Digest: c.Plan, Approved: true, Phase: "awaiting_acceptance", Final: digest(c)}
	work := Issue{Number: 2, Approved: true, Phase: "working",
		Plan: Plan{Proposal: Proposal{Tickets: []Ticket{{ID: "a", Depends: []string{"b"}}, {ID: "b"}}}},
		Runs: map[string]Run{
			"a": {Status: "queued"},
			"b": {Status: "needs_check", Reason: "worker disconnected", Attempts: []Attempt{
				{Number: 1, Candidate: "earlier-b"}, {Number: 2, Notes: "last receipt missing"},
			}},
		}}
	st := State{Issues: []Issue{delivery, work}}
	rows := s.rows(st, &work, 3)
	if len(rows) != 3 || !strings.Contains(rows[0].label, "Check attempt  #2  b / 2") ||
		!strings.Contains(rows[1].label, "Accept delivery  #1") || !strings.Contains(rows[2].label, "earlier-b") {
		t.Fatalf("expected B and C before candidate history, got %v", rows)
	}
	if detail := rows[0].load(); !strings.Contains(detail, "worker disconnected") ||
		!strings.Contains(detail, "last receipt missing") || strings.Contains(detail, "earlier-b") {
		t.Fatalf("wrong interrupted attempt: %s", detail)
	}
	detail, action, view := s.openDeskDetail(rows[1])
	if !strings.Contains(detail, delivery.Final) || !strings.Contains(detail, "+final C") ||
		!strings.Contains(detail, "1 passed") || strings.Contains(detail, "C passed") ||
		view == nil || !strings.Contains(view.testLog, "C passed") || !strings.Contains(view.testLog, delivery.Final) {
		t.Fatalf("wrong final receipt: %s", detail)
	}
	if action == nil || action.issue != delivery.Number || action.digest != delivery.Final {
		t.Fatalf("pending detail did not bind the delivery: %+v", action)
	}
	st.Issues[0].Final = "wrong-digest"
	if detail, action, view := s.openDeskDetail(s.inboxRows(st)[1]); action != nil || view != nil ||
		!strings.Contains(detail, "does not match") || strings.Contains(detail, "+final C") {
		t.Fatalf("displayed an unverified patch: %s", detail)
	}
	if err := os.Remove(s.artifactPath(delivery.Number, c.Ticket, c.Attempt, "candidate")); err != nil {
		t.Fatal(err)
	}
	if detail, action, view := s.openDeskDetail(rows[1]); action != nil || view != nil || !strings.Contains(detail, "candidate.json") {
		t.Fatalf("missing candidate left an action: %s, %+v", detail, action)
	}
}

func TestInboxOnlyShowsOutstandingDecisions(t *testing.T) {
	s := Store{}
	old := Issue{Number: 1, Phase: "draft", Digest: "obsolete"}
	i := Issue{Number: 2, Phase: "draft", Plan: Plan{Proposal: Proposal{Goal: "new plan"}}}
	i.Digest = digest(i.Plan)
	st := State{Issues: []Issue{old, i}}
	rows := s.inboxRows(st)
	if len(rows) != 1 || !strings.Contains(rows[0].label, "Review plan  #2") ||
		!strings.Contains(rows[0].load(), "new plan") || !strings.Contains(rows[0].load(), i.Digest) {
		t.Fatalf("wrong draft: %v", rows)
	}
	if _, action, _ := s.openDeskDetail(rows[0]); action == nil || !action.approvePlan || action.issue != i.Number || action.digest != i.Digest {
		t.Fatalf("pending detail did not bind the plan: %+v", action)
	}
	st.Issues[1].Number = 0
	if detail, action, _ := s.openDeskDetail(s.inboxRows(st)[0]); action != nil || !strings.Contains(detail, "Plan changed") {
		t.Fatalf("displayed an unnumbered plan: %s, %+v", detail, action)
	}
	zero := 0
	if err := s.recordPlanApproval(t.Context(), &zero, i.Digest, "fixture-command"); !errors.Is(err, errApprovalDigest) {
		t.Fatalf("expected an invalid Issue error, got %v", err)
	}
	st.Issues[1].Number = i.Number
	st.Issues[1].Digest = "changed"
	if detail, action, _ := s.openDeskDetail(s.inboxRows(st)[0]); action != nil || !strings.Contains(detail, "Plan changed") {
		t.Fatalf("displayed an unverified plan: %s, %+v", detail, action)
	}
	for _, tt := range []struct{ phase, final, label string }{
		{"working", "", ""}, {"needs_check", "", "Check integration"}, {"blocked", "final", "Check integration"},
		{"summary_pending", "final", "#2  integration"}, {"awaiting_acceptance", "final", "Accept delivery"},
		{"accepted", "final", "#2  integration"}, {"closed", "final", "#2  integration"}, {"closed", "", ""},
	} {
		t.Run(tt.phase+tt.final, func(t *testing.T) {
			st.Issues[1] = Issue{Number: 2, Approved: true, Phase: tt.phase, Final: tt.final,
				Accepted: tt.phase == "accepted", Reason: "inspect integration"}
			rows := s.inboxRows(st)
			if tt.label == "" {
				if len(rows) != 0 {
					t.Fatalf("unexpected rows %v", rows)
				}
				return
			}
			if len(rows) != 1 || !strings.HasPrefix(rows[0].label, tt.label) {
				t.Fatalf("expected one %q row, got %v", tt.label, rows)
			}
			if tt.phase == "needs_check" && !strings.Contains(rows[0].detail, "inspect integration") {
				t.Fatalf("missing reason: %q", rows[0].detail)
			}
		})
	}
}
