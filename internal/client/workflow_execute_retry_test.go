package client

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/16deng/bean-agent/internal/domain"
)

const executeRetryFixtureProject = "retry-fixture-project"

func executeRetryFixture() (domain.WorkflowExecuteRetryRequest, domain.WorkflowExecuteRetryReceipt) {
	request := domain.WorkflowExecuteRetryRequest{
		WorkflowRunRequest: domain.WorkflowRunRequest{
			Revision: 2, Digest: strings.Repeat("b", 64), IssueKey: "edit-guide", IdempotencyKey: "owner-check",
		},
		BaseCommit: strings.Repeat("a", 40), PreviousRunID: "run_" + strings.Repeat("c", 64), PreviousAttempt: 3,
		WorkerStopped: true, StoppedEvidence: "Owner observed exit. 🧪 �",
	}
	issueID := "issue_" + domain.Hash([]byte(executeRetryFixtureProject+":2:edit-guide"))
	runID := "run_" + domain.Hash([]byte(issueID+":execute:4"))
	checked := time.Unix(9, 0).UTC()
	receipt := domain.WorkflowExecuteRetryReceipt{
		WorkflowRunReceipt: domain.WorkflowRunReceipt{
			ProjectID: executeRetryFixtureProject, PlanRevision: request.Revision, PlanDigest: request.Digest,
			IssueKey: request.IssueKey, IssueID: issueID, RunID: runID, Attempt: 4,
			Kind: "execute", IdempotencyKey: request.IdempotencyKey, RequestPayloadSHA256: request.PayloadDigest(executeRetryFixtureProject),
			UpstreamDeliveries: []domain.WorkflowUpstreamDelivery{{IssueKey: "upstream", DeliveryID: "old-delivery", Digest: strings.Repeat("f", 64)}},
			CreatedAt:          checked,
		},
		BaseCommit: request.BaseCommit, PreviousRunID: request.PreviousRunID, PreviousAttempt: request.PreviousAttempt,
		StoppedEvidence: request.StoppedEvidence, CheckedBy: "owner", CheckedAt: checked,
	}
	return request, receipt
}

func TestClientWorkflowExecuteRetryChecksExactReceipt(t *testing.T) {
	request, receipt := executeRetryFixture()
	valid, err := json.Marshal(receipt)
	if err != nil {
		t.Fatal(err)
	}
	const owner = "synthetic-owner-token"
	for _, tc := range []struct {
		name, old, replacement string
		valid                  bool
	}{
		{name: "exact", valid: true},
		{"valid Unicode escape", "🧪", `\ud83e\uddea`, true},
		{"malformed Unicode escape", "�", `\ud800`, false},
		{"wrong project", receipt.ProjectID, "other-project", false},
		{"wrong revision", `"plan_revision":2`, `"plan_revision":3`, false},
		{"wrong plan digest", receipt.PlanDigest, strings.Repeat("d", 64), false},
		{"wrong Issue", receipt.IssueID, "issue_" + strings.Repeat("c", 64), false},
		{"wrong Run", receipt.RunID, "run_" + strings.Repeat("d", 64), false},
		{"wrong previous Run", receipt.PreviousRunID, "run_" + strings.Repeat("d", 64), false},
		{"wrong next attempt", `"attempt":4`, `"attempt":5`, false},
		{"wrong previous attempt", `"previous_attempt":3`, `"previous_attempt":2`, false},
		{"wrong key", receipt.IdempotencyKey, "other-key", false},
		{"wrong payload digest", receipt.RequestPayloadSHA256, strings.Repeat("d", 64), false},
		{"wrong base commit", receipt.BaseCommit, strings.Repeat("c", 40), false},
		{"wrong evidence", "observed exit", "requested stop", false},
		{"wrong checker", `"checked_by":"owner"`, `"checked_by":"main"`, false},
		{"wrong time", `"checked_at":"1970-01-01T00:00:09Z"`, `"checked_at":"1970-01-01T00:00:10Z"`, false},
		{"duplicate field", `"checked_by":"owner"`, `"checked_by":"owner","checked_by":"owner"`, false},
		{"malformed upstream", `"delivery_id":"old-delivery"`, `"delivery_id":"old-delivery","delivery_id":"old-delivery"`, false},
		{"unknown field", `"previous_attempt":3`, `"previous_attempt":3,"extra":true`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response := string(valid)
			if tc.old != "" {
				response = strings.Replace(response, tc.old, tc.replacement, 1)
				if response == string(valid) {
					t.Fatal("mutation did not change the fixture")
				}
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var got domain.WorkflowExecuteRetryRequest
				want := request
				want.PreviousRunID, want.PreviousAttempt = "", 0
				path := fmt.Sprintf("/v2/projects/%s/runs/%s/attempts/%d/execute-retry", executeRetryFixtureProject, request.PreviousRunID, request.PreviousAttempt)
				if r.Method != http.MethodPut || r.URL.Path != path || r.Header.Get("Authorization") != "Bearer "+owner ||
					json.NewDecoder(r.Body).Decode(&got) != nil || got != want {
					t.Error("request did not bind the expected route, owner credential and strict body")
				}
				_, _ = io.WriteString(w, response)
			}))
			t.Cleanup(server.Close)
			ownerClient := Client{Addr: strings.TrimPrefix(server.URL, "http://"), Token: owner}
			got, err := ownerClient.RetryWorkflowExecute(t.Context(), executeRetryFixtureProject, request)
			if tc.valid {
				if err != nil || !reflect.DeepEqual(got, receipt) {
					t.Fatalf("exact receipt: %+v (%v)", got, err)
				}
			} else if err != invalidReply || !reflect.DeepEqual(got, domain.WorkflowExecuteRetryReceipt{}) {
				t.Fatalf("accepted mutated receipt: %+v (%v)", got, err)
			}
		})
	}
}

func TestClientWorkflowExecuteRetrySanitizesFaultsAndSendsOnce(t *testing.T) {
	request, _ := executeRetryFixture()
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   error
	}{
		{"known conflict", http.StatusConflict, `{"error":"idempotency_conflict"}`, domain.KeyConflict},
		{"known stale version", http.StatusConflict, `{"error":"stale_revision"}`, domain.Stale},
		{"known fault wrong status", http.StatusBadRequest, `{"error":"idempotency_conflict"}`, invalidReply},
		{"unknown fault", http.StatusConflict, `{"error":"private SQL detail"}`, invalidReply},
		{"extra error field", http.StatusConflict, `{"error":"idempotency_conflict","stopped_evidence":"private"}`, invalidReply},
		{"duplicate error field", http.StatusConflict, `{"error":"idempotency_conflict","error":"idempotency_conflict"}`, invalidReply},
		{"non-JSON body", http.StatusInternalServerError, "private SQL detail", invalidReply},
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
			owner := Client{Addr: strings.TrimPrefix(server.URL, "http://"), Token: "synthetic-owner-token"}
			got, err := owner.RetryWorkflowExecute(t.Context(), executeRetryFixtureProject, request)
			if err != tc.want || !reflect.DeepEqual(got, domain.WorkflowExecuteRetryReceipt{}) || calls.Load() != 1 {
				t.Fatalf("got %+v (%v) after %d requests, want empty receipt and %v", got, err, calls.Load(), tc.want)
			}
		})
	}
}
