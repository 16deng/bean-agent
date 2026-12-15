package client

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/16deng/bean-agent/internal/domain"
)

func TestDeviceWorkflowReviewCompletionVerifiesTheReceipt(t *testing.T) {
	request := domain.WorkflowReviewCompletion{
		ProjectID: "fixture-project", PlanRevision: 1, PlanDigest: strings.Repeat("a", 64),
		IssueID: "fixture-issue", RunID: "fixture-run", Attempt: 2, CompletionKey: "fixture-verdict",
		DeliveryID: "fixture-delivery", DeliveryDigest: strings.Repeat("b", 64), Verdict: "approved", Reason: "Reviewed the patch.",
	}
	payload, err := request.Digest()
	if err != nil {
		t.Fatal(err)
	}
	valid := domain.WorkflowReviewCompletionReceipt{
		ProjectID: request.ProjectID, PlanRevision: request.PlanRevision, PlanDigest: request.PlanDigest,
		IssueID: request.IssueID, RunID: request.RunID, Attempt: request.Attempt, CompletionKey: request.CompletionKey,
		DeliveryID: request.DeliveryID, DeliveryDigest: request.DeliveryDigest, Verdict: request.Verdict,
		PayloadSHA: payload, RecordedAt: time.Unix(1, 0).UTC(),
	}
	raw, err := json.Marshal(valid)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name, field string
		value       any
	}{
		{name: "exact"},
		{name: "null archive flag", field: "archived", value: nil},
		{name: "different payload", field: "payload_sha256", value: strings.Repeat("d", 64)},
		{name: "different verdict", field: "verdict", value: "rejected"},
		{name: "different target", field: "delivery_digest", value: strings.Repeat("e", 64)},
	} {
		t.Run(test.name, func(t *testing.T) {
			var response map[string]any
			if err := json.Unmarshal(raw, &response); err != nil {
				t.Fatal(err)
			}
			if test.field != "" {
				response[test.field] = test.value
			}
			ticket := strings.Repeat("c", 64)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPut ||
					r.URL.Path != "/v2/projects/fixture-project/runs/fixture-run/attempts/2/review-completion-requests/fixture-verdict" ||
					r.Header.Get("Authorization") != "Device "+ticket {
					t.Error("review used the wrong route or credential")
				}
				_ = json.NewEncoder(w).Encode(response)
			}))
			t.Cleanup(server.Close)
			device, err := NewDeviceClient(server.URL, ticket)
			if err != nil {
				t.Fatal(err)
			}
			receipt, err := device.CompleteWorkflowReview(t.Context(), request)
			if test.field == "" {
				if err != nil || receipt != valid {
					t.Fatalf("exact reply: %+v (%v)", receipt, err)
				}
			} else if err != invalidReply || receipt != (domain.WorkflowReviewCompletionReceipt{}) {
				t.Fatalf("accepted an inexact reply: %+v (%v)", receipt, err)
			}
		})
	}
}
