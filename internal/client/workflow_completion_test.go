package client

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/16deng/bean-agent/internal/domain"
)

func TestDeviceWorkflowCompletionVerifiesTheReceipt(t *testing.T) {
	request := domain.WorkflowExecuteCompletion{
		ProjectID: "fixture-project", PlanRevision: 1, PlanDigest: strings.Repeat("a", 64),
		IssueID: "fixture-issue", RunID: "fixture-run", Attempt: 1, CompletionKey: "fixture-once",
		WorkflowDeliveryEvidence: domain.WorkflowDeliveryEvidence{Summary: "Fixture result", Checks: []domain.WorkflowCheckResult{}},
		WorkNote:                 "Note",
	}
	_, delivery, payload, err := request.Digests()
	if err != nil {
		t.Fatal(err)
	}
	deliveryID, noteID := request.EvidenceIDs()
	valid := domain.WorkflowCompletionReceipt{
		ProjectID: request.ProjectID, PlanRevision: request.PlanRevision, PlanDigest: request.PlanDigest,
		IssueID: request.IssueID, RunID: request.RunID, Attempt: request.Attempt, CompletionKey: request.CompletionKey,
		DeliveryID: deliveryID, WorkNoteID: noteID, PayloadSHA: payload, DeliveryDigest: delivery,
	}
	for _, test := range []struct {
		name, field, value string
	}{
		{"exact", "", ""},
		{"different payload", "payload_sha256", strings.Repeat("b", 64)},
		{"different delivery", "delivery_id", "different-delivery"},
		{"missing note", "work_note_id", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			raw, err := json.Marshal(valid)
			if err != nil {
				t.Fatal(err)
			}
			var response map[string]any
			if err := json.Unmarshal(raw, &response); err != nil {
				t.Fatal(err)
			}
			switch {
			case test.field == "":
			case test.value == "":
				delete(response, test.field)
			default:
				response[test.field] = test.value
			}
			ticket := strings.Repeat("c", 64)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPut ||
					r.URL.Path != "/v2/projects/fixture-project/runs/fixture-run/attempts/1/completion-requests/fixture-once" ||
					r.Header.Get("Authorization") != "Device "+ticket {
					t.Error("completion used the wrong route or credential type")
				}
				_ = json.NewEncoder(w).Encode(response)
			}))
			t.Cleanup(server.Close)
			worker, err := NewDeviceClient(server.URL, ticket)
			if err != nil {
				t.Fatal(err)
			}
			receipt, err := worker.CompleteWorkflowExecute(t.Context(), request)
			if test.field == "" {
				if err != nil || receipt != valid {
					t.Fatalf("exact reply: %+v (%v)", receipt, err)
				}
			} else if err != invalidReply || receipt != (domain.WorkflowCompletionReceipt{}) {
				t.Fatalf("accepted a mismatched reply: %+v (%v)", receipt, err)
			}
		})
	}
}
