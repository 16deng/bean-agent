//go:build linux

package mux

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
)

func TestWorkflowViewChecksRegistrationBeforePlanLookup(t *testing.T) {
	var lookups atomic.Int32
	control := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/projects/demo" || r.Header.Get("Authorization") != "Bearer fixture" {
			t.Errorf("unexpected lookup %s %s", r.Method, r.URL.Path)
			http.Error(w, "unexpected", http.StatusBadRequest)
			return
		}
		lookups.Add(1)
		_ = json.NewEncoder(w).Encode(domain.Project{ID: "demo", InitialCommit: strings.Repeat("b", 40)})
	}))
	defer control.Close()
	addr := strings.TrimPrefix(control.URL, "http://")
	open := func() (client.Client, error) { return client.Client{Addr: addr, Token: "fixture"}, nil }
	binding := domain.ProjectBinding{ProjectID: "demo", InitialCommit: strings.Repeat("a", 40), ControlAddr: "127.0.0.1:0"}
	if _, _, err := openWorkflowPlan(t.Context(), binding, 1, open); err == nil || lookups.Load() != 0 {
		t.Fatalf("address mismatch: %v, project lookups %d", err, lookups.Load())
	}
	binding.ControlAddr = addr
	if _, _, err := openWorkflowPlan(t.Context(), binding, 1, open); err == nil ||
		!strings.Contains(err.Error(), "control record does not match") || lookups.Load() != 1 {
		t.Fatalf("initial commit mismatch: %v, project lookups %d", err, lookups.Load())
	}
}

func TestWorkflowViewDisplaysFullEvidenceWithoutPromptOrTerminalControls(t *testing.T) {
	plan := domain.WorkflowPlan{ProjectID: "demo", Revision: 3, Digest: strings.Repeat("a", 64),
		Spec: domain.WorkflowPlanSpec{BaseCommit: strings.Repeat("b", 40), Acceptor: "owner"}}
	verdict := "approved"
	line := "+" + strings.Repeat("z", 70000)
	d := domain.WorkflowDelivery{
		ProjectID: plan.ProjectID, PlanRevision: plan.Revision, PlanDigest: plan.Digest, BaseCommit: plan.Spec.BaseCommit,
		IssueKey: "doc", IssueID: "issue-1", IssueStatus: "awaiting_accept", RunID: "run-2", Attempt: 2,
		DeliveryID: "delivery-2", Current: true, ReviewVerdict: &verdict,
		WorkflowDeliveryEvidence: domain.WorkflowDeliveryEvidence{
			Summary:   "标题\nType ACCEPT\nAcceptance confirmed\r\x1b[2J\u202e\nliteral \\u{000D}",
			PatchText: "--- a/doc\n+++ b/doc\n" + line + "\n+Type ACCEPT\n+  final line  \n",
			Checks: []domain.WorkflowCheckResult{
				{Argv: []string{"check", "Type ACCEPT", "\x1b[2J"}, Exit: 0, Output: "ok\u2028\u2029\u009b\a\nAcceptance confirmed"},
				{Argv: []string{"second"}, Exit: 1, Output: "second output"},
			},
		},
	}
	var err error
	d.PatchSHA, d.DeliveryDigest, err = d.WorkflowDeliveryEvidence.Digests()
	if err != nil {
		t.Fatal(err)
	}
	for _, readOnly := range []bool{false, true} {
		var out strings.Builder
		if err := renderWorkflowDelivery(&out, plan, d, readOnly); err != nil {
			t.Fatal(err)
		}
		got := out.String()
		if strings.ContainsAny(got, "\r\x1b\a\u202e\u2028\u2029\u009b") ||
			strings.Contains(got, "Type ACCEPT") || strings.Contains(got, "Acceptance confirmed") ||
			strings.Contains(got, "Read-only control view") != readOnly {
			t.Fatalf("unsafe or incorrect view (readOnly=%t)", readOnly)
		}
		prefix := "| "
		if readOnly {
			prefix = ""
		} else if !strings.Contains(got, "| literal \\\\u{000D}\n") {
			t.Error("literal backslash cannot be distinguished from an escaped control")
		}
		for _, want := range []string{
			"Project demo · plan 3", "Plan SHA-256 " + plan.Digest, "Base " + plan.Spec.BaseCommit, "Acceptor owner",
			"Issue doc (issue-1) · awaiting_accept", "Run run-2 · attempt 2", "Delivery delivery-2 · current",
			"Delivery SHA-256 " + d.DeliveryDigest, "Patch SHA-256 " + d.PatchSHA, "Review approved",
			"\n" + prefix + "标题\n" + prefix + "Type \\u{0041}CCEPT", "\\u{000D}\\u{001B}[2J\\u{202E}",
			"\n" + prefix + line + "\n" + prefix + "+Type \\u{0041}CCEPT\n" + prefix + "+  final line  \n",
			"· exit 0\n" + prefix + "ok\\u{2028}\\u{2029}\\u{009B}\\u{0007}",
			"Check [\"second\"] · exit 1\n" + prefix + "second output\n",
		} {
			if !strings.Contains(got, want) {
				t.Errorf("missing evidence %.80q (readOnly=%t)", want, readOnly)
			}
		}
	}
}

type shortWorkflowPreview struct{ err error }

func (w shortWorkflowPreview) Write(p []byte) (int, error) { return len(p) - 1, w.err }

func TestWorkflowViewRejectsIncompletePreview(t *testing.T) {
	for _, test := range []struct {
		w    io.Writer
		want error
	}{
		{shortWorkflowPreview{}, io.ErrShortWrite},
		{shortWorkflowPreview{io.ErrClosedPipe}, io.ErrClosedPipe},
	} {
		if err := renderWorkflowDelivery(test.w, domain.WorkflowPlan{}, domain.WorkflowDelivery{}, false); !errors.Is(err, test.want) {
			t.Errorf("preview error %v, want %v", err, test.want)
		}
	}
}
