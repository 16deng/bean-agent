package client

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/16deng/bean-agent/internal/domain"
)

func TestWorkflowExecuteManifestExactReply(t *testing.T) {
	ticket := domain.Hash([]byte("synthetic device"))
	request := domain.WorkflowStartRequest{RunID: "run_" + domain.Hash([]byte("run")), Attempt: 2, Revision: 3,
		Digest: domain.Hash([]byte("plan")), Harness: "fixture", BaseCommit: strings.Repeat("a", 40)}
	want := domain.WorkflowExecuteManifest{
		WorkflowStartReceipt: domain.WorkflowStartReceipt{ProjectID: "project-a", PlanRevision: request.Revision, PlanDigest: request.Digest,
			RunID: request.RunID, IssueID: "issue_" + domain.Hash([]byte("issue")), Attempt: request.Attempt,
			Harness: request.Harness, BaseCommit: request.BaseCommit, Status: "running"},
		IssueKey: "build", Title: "Build the requested change 🧪", Role: "developer", WritePaths: []string{"src/main.go"},
		ChecksResolved: domain.WorkflowChecks{{"go", "test", "./src"}},
		KnowledgeManifest: &domain.KnowledgeManifest{BudgetBytes: 128, Entries: []domain.KnowledgeEntry{{
			KnowledgeChoice: domain.KnowledgeChoice{ProjectMarkdownReceipt: domain.ProjectMarkdownReceipt{Alias: "guide", Version: 1,
				Digest: domain.Hash([]byte("note"))}, Reason: "Approved guide"}, TitleHash: domain.Hash([]byte("title")),
		}}},
		UpstreamDeliveries: []domain.WorkflowUpstreamDelivery{{IssueKey: "source", DeliveryID: "delivery-a", Digest: domain.Hash([]byte("patch"))}},
	}
	raw, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name, field, substitute string
	}{
		{name: "exact"},
		{"different project", `"project_id":"project-a"`, `"project_id":"project-b"`},
		{"wrong attempt", `"attempt":2`, `"attempt":1`},
		{"duplicate scope", `"role":"developer"`, `"role":"developer","role":"reviewer"`},
		{"null checks", `"checks_resolved":[["go","test","./src"]]`, `"checks_resolved":null`},
		{"invalid write path", `"src/main.go"`, `"../main.go"`},
		{"self upstream", `"issue_key":"source"`, `"issue_key":"build"`},
		{"invalid knowledge budget", `"budget_bytes":128,"entries":`, `"budget_bytes":0,"entries":`},
		{"null summary", `"alias":"guide"`, `"alias":"guide","summary_sha256":null`},
		{"empty summary", `"alias":"guide"`, `"alias":"guide","summary_sha256":""`},
		{"unpaired high in checks", `"./src"`, `".\ud800/src"`},
		{"unpaired low in paths", `"src/main.go"`, `"src/\udfff.go"`},
		{"nested disclosure", `"alias":"guide"`, `"alias":"guide","text":"unexpected body"`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			reply := strings.Replace(string(raw), "🧪", `\ud83e\uddea`, 1)
			if tt.field != "" {
				if !strings.Contains(reply, tt.field) {
					t.Fatal("could not alter fixture")
				}
				reply = strings.Replace(reply, tt.field, tt.substitute, 1)
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				path := fmt.Sprintf("/v2/projects/%s/runs/%s/attempts/%d/execute-input-manifest", want.ProjectID, want.RunID, want.Attempt)
				if r.Method != http.MethodPost || r.URL.RequestURI() != path || r.Header.Get("Authorization") != "Device "+ticket {
					t.Error("incorrect exact Device request")
				}
				var got domain.WorkflowStartRequest
				expected := request
				expected.RunID, expected.Attempt = "", 0
				if json.NewDecoder(r.Body).Decode(&got) != nil || got != expected {
					t.Error("incorrect manifest request body")
				}
				_, _ = w.Write([]byte(reply))
			}))
			defer server.Close()
			client, err := NewDeviceClient(server.URL, ticket)
			if err != nil {
				t.Fatal(err)
			}
			got, err := client.ReadWorkflowExecuteManifest(t.Context(), want.ProjectID, request)
			if tt.field == "" {
				if err != nil || !reflect.DeepEqual(got, want) {
					t.Fatalf("valid manifest did not match exact inputs (%v)", err)
				}
			} else if err != invalidReply || !reflect.DeepEqual(got, domain.WorkflowExecuteManifest{}) {
				t.Fatalf("invalid manifest exposed data or returned the wrong error (%v)", err)
			}
		})
	}
}

func TestWorkflowExecuteManifestParentSummaryOptional(t *testing.T) {
	ticket := domain.Hash([]byte("synthetic device"))
	request := domain.WorkflowStartRequest{RunID: "run_" + domain.Hash([]byte("run")), Attempt: 1, Revision: 3,
		Digest: domain.Hash([]byte("plan")), Harness: "fixture", BaseCommit: strings.Repeat("a", 40)}
	want := domain.WorkflowExecuteManifest{
		WorkflowStartReceipt: domain.WorkflowStartReceipt{ProjectID: "project-a", PlanRevision: request.Revision, PlanDigest: request.Digest,
			RunID: request.RunID, IssueID: "issue_" + domain.Hash([]byte("issue")), Attempt: request.Attempt,
			Harness: request.Harness, BaseCommit: request.BaseCommit, Status: "running"},
		IssueKey: "child", ParentIssueKey: "parent", ParentTitle: "Parent summary", Title: "Child task", Role: "developer",
		WritePaths: []string{"src/main.go"}, ChecksResolved: domain.WorkflowChecks{{"go", "test", "./src"}},
		UpstreamDeliveries: []domain.WorkflowUpstreamDelivery{},
	}
	raw, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	reply := string(raw)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(reply))
	}))
	defer server.Close()
	client, err := NewDeviceClient(server.URL, ticket)
	if err != nil {
		t.Fatal(err)
	}
	got, err := client.ReadWorkflowExecuteManifest(t.Context(), want.ProjectID, request)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("parent manifest = %+v err=%v", got, err)
	}
	for _, bad := range []string{
		strings.Replace(reply, `"parent_title":"Parent summary"`, `"parent_title":""`, 1),
		strings.Replace(reply, `"parent_issue_key":"parent"`, `"parent_issue_key":"child"`, 1),
		strings.Replace(reply, `"parent_title":"Parent summary"`, `"parent_title":"Parent","parent_title":"Other"`, 1),
	} {
		reply = bad
		if _, err := client.ReadWorkflowExecuteManifest(t.Context(), want.ProjectID, request); err != invalidReply {
			t.Fatalf("invalid parent manifest err=%v", err)
		}
	}
}
