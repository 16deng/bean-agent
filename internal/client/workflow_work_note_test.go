package client

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/16deng/bean-agent/internal/domain"
)

func TestAcceptedWorkflowWorkNoteResponse(t *testing.T) {
	const projectID, runID, body = "test-project", "run-test", "工作记录\r\n"
	digest := domain.Hash([]byte("fixture delivery"))
	delivery, note := (domain.WorkflowExecuteCompletion{RunID: runID, WorkNote: body}).EvidenceIDs()
	want := domain.WorkflowWorkNote{ProjectID: projectID, RunID: runID, DeliveryID: delivery, DeliveryDigest: digest,
		NoteID: note, Body: body, BodySHA: domain.Hash([]byte(body))}
	for _, tc := range []struct {
		name  string
		apply func(*domain.WorkflowWorkNote)
	}{
		{"exact", nil},
		{"foreign project", func(n *domain.WorkflowWorkNote) { n.ProjectID = "other-project" }},
		{"wrong delivery", func(n *domain.WorkflowWorkNote) { n.DeliveryID = "different-delivery" }},
		{"wrong delivery digest", func(n *domain.WorkflowWorkNote) { n.DeliveryDigest = domain.Hash([]byte("different")) }},
		{"wrong run", func(n *domain.WorkflowWorkNote) { n.RunID = "run-other" }},
		{"wrong note", func(n *domain.WorkflowWorkNote) { n.NoteID = "note-other" }},
		{"modified body", func(n *domain.WorkflowWorkNote) { n.Body += "!" }},
		{"missing body", func(n *domain.WorkflowWorkNote) { n.Body = ""; n.BodySHA = domain.Hash(nil) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := want
			if tc.apply != nil {
				tc.apply(&result)
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/v2/projects/"+projectID+"/deliveries/"+delivery+"/work-note" ||
					r.URL.RawQuery != "delivery_digest="+digest {
					t.Errorf("unexpected request: %s %s", r.Method, r.URL)
				}
				_ = json.NewEncoder(w).Encode(result)
			}))
			defer srv.Close()
			c := Client{Addr: strings.TrimPrefix(srv.URL, "http://")}
			got, err := c.AcceptedWorkflowWorkNote(t.Context(), projectID, delivery, digest)
			if tc.apply == nil {
				if err != nil || got != want {
					t.Fatalf("exact note: %+v (%v)", got, err)
				}
			} else if err != invalidReply || got != (domain.WorkflowWorkNote{}) {
				t.Fatalf("invalid response returned note: %+v (%v)", got, err)
			}
		})
	}
}
