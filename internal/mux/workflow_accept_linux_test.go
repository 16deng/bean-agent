//go:build linux

package mux

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
)

func workflowAcceptancePair(t *testing.T, acceptor string) (domain.WorkflowPlan, domain.WorkflowDelivery) {
	t.Helper()
	spec, digest, err := (domain.WorkflowPlanSpec{
		Goal: "check notes", BaseCommit: strings.Repeat("a", 40), Acceptor: acceptor, Reviewer: "reviewer",
		Issues: []domain.WorkflowIssueSpec{{IssueKey: "notes", Role: "writer", Title: "Notes",
			ChecksResolved: domain.WorkflowChecks{{"check", "notes"}}}},
	}).Freeze()
	if err != nil {
		t.Fatal(err)
	}
	plan := domain.WorkflowPlan{ProjectID: "demo", Revision: 2, Digest: digest, Spec: spec, Status: "approved"}
	approved := "approved"
	d := domain.WorkflowDelivery{
		ProjectID: plan.ProjectID, PlanRevision: plan.Revision, PlanDigest: digest, BaseCommit: spec.BaseCommit,
		IssueKey: "notes", IssueID: "issue", RunID: "run", Attempt: 3, DeliveryID: "delivery",
		Current: true, IssueStatus: "awaiting_accept", ReviewVerdict: &approved,
		WorkflowDeliveryEvidence: domain.WorkflowDeliveryEvidence{Summary: "checked notes",
			Checks: []domain.WorkflowCheckResult{{Argv: []string{"check", "notes"}}}},
	}
	d.PatchSHA, d.DeliveryDigest, err = d.Digests()
	if err != nil {
		t.Fatal(err)
	}
	return plan, d
}

func TestWorkflowCandidateRejectsBeforePOST(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("unacceptable delivery reached the control service")
	}))
	defer server.Close()
	c := client.Client{Addr: server.Listener.Addr().String()}
	for name, change := range map[string]func(*domain.WorkflowDelivery){
		"archived":        func(d *domain.WorkflowDelivery) { d.Current = false },
		"different plan":  func(d *domain.WorkflowDelivery) { d.PlanRevision++ },
		"different issue": func(d *domain.WorkflowDelivery) { d.IssueKey = "other" },
		"still running":   func(d *domain.WorkflowDelivery) { d.IssueStatus = "running" },
		"missing time":    func(d *domain.WorkflowDelivery) { d.IssueStatus = "accepted" },
		"unexpected time": func(d *domain.WorkflowDelivery) { now := time.Now(); d.AcceptedAt = &now },
		"missing review":  func(d *domain.WorkflowDelivery) { d.ReviewVerdict = nil },
		"failed review":   func(d *domain.WorkflowDelivery) { *d.ReviewVerdict = "rejected" },
		"missing check":   func(d *domain.WorkflowDelivery) { d.Checks = d.Checks[:0] },
		"failed check":    func(d *domain.WorkflowDelivery) { d.Checks[0].Exit = 1 },
		"changed check":   func(d *domain.WorkflowDelivery) { d.Checks[0].Argv[1] = "other" },
	} {
		t.Run(name, func(t *testing.T) {
			plan, d := workflowAcceptancePair(t, "owner")
			change(&d)
			var err error
			d.PatchSHA, d.DeliveryDigest, err = d.Digests()
			if err != nil {
				t.Fatal(err)
			}
			if r, err := acceptWorkflowCandidate(t.Context(), c, plan, d); err == nil || r != (domain.WorkflowAcceptanceReceipt{}) {
				t.Fatalf("got %+v, %v", r, err)
			}
		})
	}
}

func TestWorkflowAcceptanceExactReceipt(t *testing.T) {
	type receipt = domain.WorkflowAcceptanceReceipt
	call := func(t *testing.T, plan domain.WorkflowPlan, d domain.WorkflowDelivery, respond func(http.ResponseWriter)) (receipt, error) {
		t.Helper()
		var calls atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			var req domain.WorkflowAcceptanceRequest
			if r.Method != http.MethodPost || r.URL.Path != "/v2/projects/demo/deliveries/delivery/accept" ||
				json.NewDecoder(r.Body).Decode(&req) != nil || req.DeliveryDigest != d.DeliveryDigest {
				t.Error("unexpected acceptance request")
			}
			respond(w)
		}))
		defer server.Close()
		got, err := acceptWorkflowCandidate(t.Context(), client.Client{Addr: server.Listener.Addr().String()}, plan, d)
		if calls.Load() != 1 {
			t.Fatalf("sent %d requests, want exactly one", calls.Load())
		}
		return got, err
	}

	when := time.Unix(1750000000, 123000).UTC()
	matching := func(d domain.WorkflowDelivery, signer string) receipt {
		return receipt{
			ProjectID: d.ProjectID, PlanRevision: d.PlanRevision, PlanDigest: d.PlanDigest,
			IssueID: d.IssueID, RunID: d.RunID, Attempt: d.Attempt, DeliveryID: d.DeliveryID,
			DeliveryDigest: d.DeliveryDigest, AcceptedBy: signer, AcceptedAt: when,
		}
	}
	for _, tc := range []struct {
		name, acceptor, signer string
		replay                 bool
	}{
		{"owner", "owner", "owner", false},
		{"owner remains authorized", "main", "owner", false},
		{"original main receipt", "main", "main", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan, d := workflowAcceptancePair(t, tc.acceptor)
			if tc.replay {
				d.IssueStatus, d.AcceptedAt = "accepted", &when
			}
			want := matching(d, tc.signer)
			got, err := call(t, plan, d, func(w http.ResponseWriter) { _ = json.NewEncoder(w).Encode(want) })
			if err != nil || got != want {
				t.Fatalf("receipt %+v, %v, want %+v", got, err, want)
			}
		})
	}

	plan, d := workflowAcceptancePair(t, "owner")
	d.IssueStatus, d.AcceptedAt = "accepted", &when
	original := matching(d, "owner")
	unconfirmed := func(t *testing.T, respond func(http.ResponseWriter)) {
		t.Helper()
		got, err := call(t, plan, d, respond)
		if got != (receipt{}) || err == nil || !strings.Contains(err.Error(), "without --accept") || strings.Contains(err.Error(), "untrusted") {
			t.Fatalf("expected safe read-only reconciliation guidance, got %+v, %v", got, err)
		}
	}
	for name, change := range map[string]func(*receipt){
		"unauthorized main": func(r *receipt) { r.AcceptedBy = "main" },
		"wrong time":        func(r *receipt) { r.AcceptedAt = when.Add(time.Microsecond) },
		"wrong revision":    func(r *receipt) { r.PlanRevision++ },
		"wrong plan":        func(r *receipt) { r.PlanDigest = domain.Hash(nil) },
		"wrong issue":       func(r *receipt) { r.IssueID = "other" },
		"wrong run":         func(r *receipt) { r.RunID = "other" },
		"wrong attempt":     func(r *receipt) { r.Attempt++ },
		"wrong digest":      func(r *receipt) { r.DeliveryDigest = domain.Hash(nil) },
	} {
		t.Run(name, func(t *testing.T) {
			reply := original
			change(&reply)
			unconfirmed(t, func(w http.ResponseWriter) { _ = json.NewEncoder(w).Encode(reply) })
		})
	}
	d.IssueStatus, d.AcceptedAt = "awaiting_accept", nil
	t.Run("lost", func(t *testing.T) {
		unconfirmed(t, func(http.ResponseWriter) { panic(http.ErrAbortHandler) })
	})
	t.Run("unknown fault", func(t *testing.T) {
		unconfirmed(t, func(w http.ResponseWriter) { http.Error(w, `{"error":"untrusted"}`, http.StatusInternalServerError) })
	})
	t.Run("denied", func(t *testing.T) {
		got, err := call(t, plan, d, func(w http.ResponseWriter) { http.Error(w, `{"error":"scope_denied"}`, http.StatusForbidden) })
		if got != (receipt{}) || !errors.Is(err, domain.Denied) {
			t.Fatalf("lost refusal: %+v, %v", got, err)
		}
	})
}
