package client

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/16deng/bean-agent/internal/domain"
)

func TestWorkflowDeliveryRequiresExactEvidence(t *testing.T) {
	delivery := domain.WorkflowDelivery{
		ProjectID: "project-a", PlanRevision: 1, PlanDigest: strings.Repeat("a", 64), BaseCommit: strings.Repeat("b", 40),
		IssueID: "issue-1", IssueKey: "doc", RunID: "run-1", Attempt: 1, DeliveryID: "delivery-1",
		IssueStatus: "awaiting_accept",
		WorkflowDeliveryEvidence: domain.WorkflowDeliveryEvidence{
			Checks:  []domain.WorkflowCheckResult{{Argv: []string{"printf", "%s", ""}, Exit: 0, Output: ""}},
			Summary: "No source changes",
		},
	}
	var err error
	delivery.PatchSHA, delivery.DeliveryDigest, err = delivery.WorkflowDeliveryEvidence.Digests()
	if err != nil {
		t.Fatal(err)
	}
	wire, err := json.Marshal(delivery)
	if err != nil {
		t.Fatal(err)
	}
	original := string(wire)
	for _, tc := range []struct {
		name, response string
		valid          bool
	}{
		{"valid empty evidence", original, true},
		{"null patch", strings.Replace(original, `"patch_text":""`, `"patch_text":null`, 1), false},
		{"null current", strings.Replace(original, `"current":false`, `"current":null`, 1), false},
		{"duplicate exit", strings.Replace(original, `"exit":0`, `"exit":0,"exit":0`, 1), false},
		{"missing exit", strings.Replace(original, `"exit":0,`, "", 1), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/v2/projects/project-a/deliveries/delivery-1" {
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
				}
				_, _ = w.Write([]byte(tc.response))
			}))
			t.Cleanup(server.Close)
			c := Client{Addr: strings.TrimPrefix(server.URL, "http://")}
			read, err := c.WorkflowDelivery(t.Context(), delivery.ProjectID, delivery.DeliveryID)
			if tc.valid {
				if err != nil || !reflect.DeepEqual(read, delivery) {
					t.Fatalf("delivery did not round-trip: %+v (%v)", read, err)
				}
			} else if !errors.Is(err, invalidReply) {
				t.Fatalf("malformed evidence was readable: %+v (%v)", read, err)
			}
		})
	}
}
