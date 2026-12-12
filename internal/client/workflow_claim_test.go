package client

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/16deng/bean-agent/internal/domain"
)

func TestClaimWorkflowRunReceipt(t *testing.T) {
	ticket := domain.Hash([]byte("synthetic worker ticket"))
	request := domain.WorkflowClaimRequest{
		RunID: "run_" + domain.Hash([]byte("run")), Revision: 3,
		Digest: domain.Hash([]byte("approved plan")), Harness: "isolated-fixture",
	}
	delivery := domain.WorkflowUpstreamDelivery{
		IssueKey: "source", DeliveryID: "delivery-a", Digest: domain.Hash([]byte("accepted patch")),
	}
	want := domain.WorkflowClaimReceipt{
		ProjectID: "project-a", PlanRevision: request.Revision, PlanDigest: request.Digest, RunID: request.RunID,
		Attempt: 2, IssueID: "issue_" + domain.Hash([]byte("issue")), IssueKey: "Docs_2", Kind: "execute",
		Device: "worker-A", Generation: domain.Hash([]byte("public generation")), Harness: request.Harness, Status: "claimed",
		BaseCommit: strings.Repeat("a", 40), WritePaths: []string{"docs", "scripts/build.sh"},
		UpstreamDeliveries: []domain.WorkflowUpstreamDelivery{delivery},
	}
	encoded, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	pin, err := json.Marshal(delivery)
	if err != nil {
		t.Fatal(err)
	}

	for _, tt := range []struct {
		name      string
		old, new  string
		status    int
		wantError error
	}{
		{name: "claimed"},
		{name: "explicit empty write scope and dependencies"},
		{name: "wrong project", old: want.ProjectID, new: "project-b", wantError: invalidReply},
		{name: "wrong run", old: want.RunID, new: "run_" + domain.Hash(nil), wantError: invalidReply},
		{name: "wrong revision", old: `"plan_revision":3`, new: `"plan_revision":4`, wantError: invalidReply},
		{name: "wrong plan digest", old: want.PlanDigest, new: domain.Hash(nil), wantError: invalidReply},
		{name: "wrong kind", old: `"kind":"execute"`, new: `"kind":"review"`, wantError: invalidReply},
		{name: "wrong status", old: `"status":"claimed"`, new: `"status":"running"`, wantError: invalidReply},
		{name: "wrong harness", old: request.Harness, new: "different-harness", wantError: invalidReply},
		{name: "nonpositive attempt", old: `"attempt":2`, new: `"attempt":0`, wantError: invalidReply},
		{name: "oversized attempt", old: `"attempt":2`, new: `"attempt":2147483648`, wantError: invalidReply},
		{name: "malformed issue ID", old: want.IssueID, new: "issue_bad", wantError: invalidReply},
		{name: "invalid issue key", old: want.IssueKey, new: "../issue", wantError: invalidReply},
		{name: "invalid device", old: want.Device, new: "invalid device", wantError: invalidReply},
		{name: "invalid generation", old: want.Generation, new: "invalid-generation", wantError: invalidReply},
		{name: "ticket in generation", old: want.Generation, new: ticket, wantError: invalidReply},
		{name: "ticket in device", old: want.Device, new: ticket, wantError: invalidReply},
		{name: "invalid base commit", old: want.BaseCommit, new: "HEAD", wantError: invalidReply},
		{name: "unsafe write path", old: `"docs"`, new: `"docs/../secret"`, wantError: invalidReply},
		{name: "git metadata write path", old: `"docs"`, new: `"docs/.GiT/config"`, wantError: invalidReply},
		{name: "missing paths", old: `"write_paths":["docs","scripts/build.sh"],`, wantError: invalidReply},
		{name: "null paths", old: `["docs","scripts/build.sh"]`, new: `null`, wantError: invalidReply},
		{name: "null write path", old: `"docs"`, new: `null`, wantError: invalidReply},
		{name: "invalid UTF-8 path", old: `"docs"`, new: "\"bad\xffpath\"", wantError: invalidReply},
		{name: "null dependencies", old: `[` + string(pin) + `]`, new: `null`, wantError: invalidReply},
		{name: "null dependency", old: string(pin), new: `null`, wantError: invalidReply},
		{name: "duplicate dependency", old: string(pin), new: string(pin) + `,` + string(pin), wantError: invalidReply},
		{name: "duplicate delivery ID", old: string(pin), new: string(pin) + `,` + strings.Replace(string(pin), delivery.IssueKey, "second", 1), wantError: invalidReply},
		{name: "self dependency", old: delivery.IssueKey, new: want.IssueKey, wantError: invalidReply},
		{name: "malformed upstream digest", old: delivery.Digest, new: "bad", wantError: invalidReply},
		{name: "invalid upstream delivery ID", old: delivery.DeliveryID, new: "../bad", wantError: invalidReply},
		{name: "extra upstream field", old: `"issue_key":"source"`, new: `"issue_key":"source","status":"accepted"`, wantError: invalidReply},
		{name: "duplicate receipt field", old: `"attempt":2`, new: `"attempt":2,"attempt":2`, wantError: invalidReply},
		{name: "extra receipt field", old: `"attempt":2`, new: `"attempt":2,"role":"admin"`, wantError: invalidReply},
		{name: "unexpected success", status: http.StatusCreated, wantError: invalidReply},
		{name: "invalid ticket", status: http.StatusUnauthorized, wantError: domain.InvalidDeviceTicket},
		{name: "denied", status: http.StatusForbidden, wantError: domain.Denied},
	} {
		t.Run(tt.name, func(t *testing.T) {
			expected := want
			reply := string(encoded)
			if tt.name == "explicit empty write scope and dependencies" {
				reply = strings.Replace(reply, `["docs","scripts/build.sh"]`, `[]`, 1)
				reply = strings.Replace(reply, `[`+string(pin)+`]`, `[]`, 1)
				expected.WritePaths = []string{}
				expected.UpstreamDeliveries = []domain.WorkflowUpstreamDelivery{}
			}
			if tt.old != "" {
				if !strings.Contains(reply, tt.old) {
					t.Fatalf("mutation target %q is absent from receipt", tt.old)
				}
				reply = strings.Replace(reply, tt.old, tt.new, 1)
			}
			status := tt.status
			if status == 0 {
				status = http.StatusOK
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				path := "/v2/projects/" + want.ProjectID + "/runs/" + want.RunID + "/claim"
				if r.Method != http.MethodPut || r.URL.RequestURI() != path || r.Header.Get("Authorization") != "Device "+ticket {
					t.Errorf("unexpected claim request %s %s", r.Method, r.URL.RequestURI())
				}
				body, err := io.ReadAll(r.Body)
				expectedBody := fmt.Sprintf(`{"revision":3,"digest":%q,"harness":%q}`, request.Digest, request.Harness)
				if err != nil || strings.TrimSpace(string(body)) != expectedBody {
					t.Errorf("request body = %s, error = %v", body, err)
				}
				w.WriteHeader(status)
				fmt.Fprint(w, reply)
			}))
			defer server.Close()
			worker, err := NewDeviceClient(server.URL, ticket)
			if err != nil {
				t.Fatal(err)
			}
			got, err := worker.ClaimWorkflowRun(t.Context(), want.ProjectID, request)
			if err != tt.wantError {
				t.Fatalf("ClaimWorkflowRun() error = %v, want %v", err, tt.wantError)
			}
			if err != nil {
				expected = domain.WorkflowClaimReceipt{}
			}
			if !reflect.DeepEqual(got, expected) {
				t.Fatalf("receipt = %+v, want %+v", got, expected)
			}
		})
	}
}

func TestClaimWorkflowRunRejectsInvalidInputBeforeSending(t *testing.T) {
	runID := "run_" + domain.Hash([]byte("run"))
	digest := domain.Hash([]byte("plan"))
	worker := DeviceClient{}
	outOfRange := int64(math.MaxInt32) + 1
	for _, tt := range []struct {
		name, project string
		request       domain.WorkflowClaimRequest
	}{
		{"project", "../other", domain.WorkflowClaimRequest{RunID: runID, Revision: 1, Digest: digest, Harness: "fixture"}},
		{"run ID", "project-a", domain.WorkflowClaimRequest{RunID: "../other", Revision: 1, Digest: digest, Harness: "fixture"}},
		{"untyped run ID", "project-a", domain.WorkflowClaimRequest{RunID: strings.TrimPrefix(runID, "run_"), Revision: 1, Digest: digest, Harness: "fixture"}},
		{"zero revision", "project-a", domain.WorkflowClaimRequest{RunID: runID, Revision: 0, Digest: digest, Harness: "fixture"}},
		{"out of range revision", "project-a", domain.WorkflowClaimRequest{RunID: runID, Revision: int(outOfRange), Digest: digest, Harness: "fixture"}},
		{"digest", "project-a", domain.WorkflowClaimRequest{RunID: runID, Revision: 1, Digest: "digest", Harness: "fixture"}},
		{"harness", "project-a", domain.WorkflowClaimRequest{RunID: runID, Revision: 1, Digest: digest, Harness: "../fixture"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := worker.ClaimWorkflowRun(t.Context(), tt.project, tt.request)
			if err != domain.Invalid || !reflect.DeepEqual(got, domain.WorkflowClaimReceipt{}) {
				t.Fatalf("ClaimWorkflowRun() = %+v, %v, want empty receipt and invalid request", got, err)
			}
		})
	}
	request := domain.WorkflowClaimRequest{RunID: runID, Revision: 1, Digest: digest, Harness: "fixture"}
	if _, err := worker.ClaimWorkflowRun(t.Context(), "project-a", request); err != domain.InvalidDeviceTicket {
		t.Fatalf("ClaimWorkflowRun() with an unauthenticated client returned %v", err)
	}
}
