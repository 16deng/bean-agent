package client

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/16deng/bean-agent/internal/domain"
)

func TestDeviceWorkflowEligibleRunsChecksSelectors(t *testing.T) {
	const project, ticket = "fixture-project", "1234567890abcdef1234567890abcdef1234567890abcdef1234567890abcdef"
	execute := domain.WorkflowEligibleRunsRequest{Harness: "fixture", Role: "developer", Kind: "execute", Limit: 2}
	review := domain.WorkflowEligibleRunsRequest{Harness: execute.Harness, Role: "reviewer", Kind: "review", Limit: execute.Limit}
	first := domain.WorkflowEligibleRun{
		ProjectID: project, PlanRevision: 3, PlanDigest: domain.Hash([]byte("plan fixture")),
		IssueID: "issue_" + domain.Hash([]byte("issue one")), IssueKey: "issue-one",
		RunID: "run_" + domain.Hash([]byte("execute one")), Attempt: 1, Kind: "execute",
	}
	second := first
	second.IssueID, second.IssueKey = "issue_"+domain.Hash([]byte("issue two")), "issue-two"
	second.RunID = "run_" + domain.Hash([]byte("execute two"))
	reviewerRun := first
	reviewerRun.Kind, reviewerRun.RunID, reviewerRun.Attempt = "review", "run_"+domain.Hash([]byte("review")), 2
	reviewerRun.TargetRunID, reviewerRun.TargetAttempt = first.RunID, first.Attempt
	reviewerRun.TargetDeliveryID, _ = (domain.WorkflowExecuteCompletion{RunID: first.RunID}).EvidenceIDs()
	reviewerRun.TargetDeliveryDigest = domain.Hash([]byte("delivery fixture"))

	encode := func(runs ...domain.WorkflowEligibleRun) string {
		t.Helper()
		raw, err := json.Marshal(runs)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	validExecute, validReview := encode(first, second), encode(reviewerRun)
	mixedPlan := second
	mixedPlan.PlanRevision++
	wrongTarget := reviewerRun
	wrongTarget.TargetRunID = second.RunID
	duplicateIssue := first
	duplicateIssue.RunID = second.RunID
	duplicateRun := second
	duplicateRun.RunID = first.RunID
	alternateKind := first
	alternateKind.Kind = "review"
	for _, tc := range []struct {
		name    string
		request domain.WorkflowEligibleRunsRequest
		reply   string
		want    []domain.WorkflowEligibleRun
	}{
		{"execute order", execute, validExecute, []domain.WorkflowEligibleRun{first, second}},
		{"review target", review, validReview, []domain.WorkflowEligibleRun{reviewerRun}},
		{"empty", execute, "[]", []domain.WorkflowEligibleRun{}},
		{"null", execute, "null", nil},
		{"too many rows", execute, encode(first, second, reviewerRun), nil},
		{"oversized bytes", execute, strings.Repeat(" ", 2200) + "[]", nil},
		{"different project", execute, strings.Replace(validExecute, project, "other-project", 1), nil},
		{"different kind", execute, encode(alternateKind), nil},
		{"mixed plans", execute, encode(first, mixedPlan), nil},
		{"duplicate Issue", execute, encode(first, duplicateIssue), nil},
		{"duplicate Run", execute, encode(first, duplicateRun), nil},
		{"ticket in metadata", execute, strings.Replace(encode(first), first.PlanDigest, ticket, 1), nil},
		{"ticket digest in metadata", execute, strings.Replace(encode(first), first.PlanDigest, domain.Hash([]byte(ticket)), 1), nil},
		{"bad plan digest", execute, strings.Replace(validExecute, first.PlanDigest, "bad", 1), nil},
		{"extra credentials field", execute, strings.Replace(validExecute, `"attempt":1`, `"attempt":1,"device_ticket":"private"`, 1), nil},
		{"extra target on execute", execute, strings.Replace(validExecute, `"attempt":1`, `"attempt":1,"target_run_id":""`, 1), nil},
		{"duplicate field", execute, strings.Replace(validExecute, `"attempt":1`, `"attempt":1,"attempt":1`, 1), nil},
		{"wrong predecessor", review, strings.Replace(validReview, `"target_attempt":1`, `"target_attempt":2`, 1), nil},
		{"missing target digest", review, strings.Replace(validReview, `"target_delivery_sha256":"`+reviewerRun.TargetDeliveryDigest+`",`, "", 1), nil},
		{"inexact delivery", review, encode(wrongTarget), nil},
		{"malformed UTF-8", execute, strings.Replace(validExecute, project, "project-\xff", 1), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var sent domain.WorkflowEligibleRunsRequest
				if r.Method != http.MethodPost || r.URL.Path != "/v2/projects/"+project+"/eligible-runs" ||
					r.Header.Get("Authorization") != "Device "+ticket || json.NewDecoder(r.Body).Decode(&sent) != nil || sent != tc.request {
					t.Error("lookup did not use the exact route, Device credential, and body scope")
				}
				_, _ = io.WriteString(w, tc.reply)
			}))
			t.Cleanup(server.Close)
			device, err := NewDeviceClient(server.URL, ticket)
			if err != nil {
				t.Fatal(err)
			}
			got, err := device.ListWorkflowEligibleRuns(t.Context(), project, tc.request)
			if tc.want == nil {
				if got != nil || err != invalidReply {
					t.Fatalf("invalid selector response: %+v (%v)", got, err)
				}
			} else if err != nil || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("selectors: %+v (%v), want %+v", got, err, tc.want)
			}
		})
	}
}

func TestDeviceWorkflowEligibleRunsReturnsKnownFaultAndSendsOnce(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   error
	}{
		{"revoked", http.StatusUnauthorized, `{"error":"invalid_device_ticket"}`, domain.InvalidDeviceTicket},
		{"admission", http.StatusForbidden, `{"error":"scope_denied"}`, domain.Denied},
		{"redacted fault", http.StatusConflict, `{"error":"private scope detail"}`, invalidReply},
		{"lost reply", 0, "", ErrNoReply},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if tc.status == 0 {
					conn, _, err := w.(http.Hijacker).Hijack()
					if err != nil {
						t.Error(err)
						return
					}
					_ = conn.Close()
					return
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			t.Cleanup(server.Close)
			device, err := NewDeviceClient(server.URL, strings.Repeat("a", 64))
			if err != nil {
				t.Fatal(err)
			}
			request := domain.WorkflowEligibleRunsRequest{Harness: "fixture", Role: "developer", Kind: "execute", Limit: 1}
			got, err := device.ListWorkflowEligibleRuns(t.Context(), "fixture-project", request)
			if got != nil || err != tc.want || calls.Load() != 1 {
				t.Fatalf("lookup returned %+v (%v) after %d sends, want %v", got, err, calls.Load(), tc.want)
			}
		})
	}
}
