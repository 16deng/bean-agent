package client

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/16deng/bean-agent/internal/domain"
)

func TestDelegateWorkflowRunReceipt(t *testing.T) {
	request := domain.WorkflowRunRequest{Revision: 3, Digest: domain.Hash([]byte("plan")), IssueKey: "Docs_2", IdempotencyKey: "dispatch-once"}
	delivery := domain.WorkflowUpstreamDelivery{IssueKey: "source", DeliveryID: "delivery-a", Digest: domain.Hash([]byte("accepted patch"))}
	want := domain.WorkflowRunReceipt{
		ProjectID: "project-a", PlanRevision: request.Revision, PlanDigest: request.Digest, IssueKey: request.IssueKey,
		IssueID: "issue_" + domain.Hash([]byte("issue")), RunID: "run_" + domain.Hash([]byte("run")), Attempt: 1,
		Kind: "execute", IdempotencyKey: request.IdempotencyKey, RequestPayloadSHA256: request.PayloadDigest("project-a"),
		UpstreamDeliveries: []domain.WorkflowUpstreamDelivery{delivery}, CreatedAt: time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC),
	}
	upstream, err := json.Marshal(delivery)
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name      string
		status    int
		old, new  string
		wantError error
	}{
		{name: "issued or replayed"},
		{name: "explicit empty dependencies", old: string(upstream)},
		{name: "wrong project", old: `"project_id":"project-a"`, new: `"project_id":"project-b"`, wantError: invalidReply},
		{name: "wrong revision", old: `"plan_revision":3`, new: `"plan_revision":4`, wantError: invalidReply},
		{name: "wrong plan digest", old: want.PlanDigest, new: domain.Hash(nil), wantError: invalidReply},
		{name: "wrong issue key", old: `"issue_key":"Docs_2"`, new: `"issue_key":"other"`, wantError: invalidReply},
		{name: "wrong lookup key", old: want.IdempotencyKey, new: "other", wantError: invalidReply},
		{name: "wrong request digest", old: want.RequestPayloadSHA256, new: domain.Hash(nil), wantError: invalidReply},
		{name: "wrong kind", old: `"kind":"execute"`, new: `"kind":"review"`, wantError: invalidReply},
		{name: "malformed issue ID", old: want.IssueID, new: "issue_bad", wantError: invalidReply},
		{name: "malformed run ID", old: want.RunID, new: "run_bad", wantError: invalidReply},
		{name: "nonpositive attempt", old: `"attempt":1`, new: `"attempt":0`, wantError: invalidReply},
		{name: "later attempt", old: `"attempt":1`, new: `"attempt":2`, wantError: invalidReply},
		{name: "missing upstream array", old: `"upstream_deliveries":[` + string(upstream) + `],`, wantError: invalidReply},
		{name: "null upstream array", old: `[` + string(upstream) + `]`, new: `null`, wantError: invalidReply},
		{name: "duplicate dependency key", old: string(upstream), new: string(upstream) + `,` + string(upstream), wantError: invalidReply},
		{name: "malformed upstream digest", old: delivery.Digest, new: "bad", wantError: invalidReply},
		{name: "unsafe upstream delivery ID", old: delivery.DeliveryID, new: "../bad", wantError: invalidReply},
		{name: "extra upstream field", old: `"issue_key":"source"`, new: `"issue_key":"source","status":"accepted"`, wantError: invalidReply},
		{name: "duplicate receipt field", old: `"attempt":1`, new: `"attempt":1,"attempt":1`, wantError: invalidReply},
		{name: "unexpected success status", status: http.StatusCreated, wantError: invalidReply},
		{name: "idempotency conflict", status: http.StatusConflict, wantError: domain.KeyConflict},
	} {
		t.Run(tt.name, func(t *testing.T) {
			encoded, err := json.Marshal(want)
			if err != nil {
				t.Fatal(err)
			}
			status := tt.status
			if status == 0 {
				status = http.StatusOK
			}
			reply := string(encoded)
			if tt.old != "" {
				if !strings.Contains(reply, tt.old) {
					t.Fatalf("mutation target %q is absent from receipt", tt.old)
				}
				reply = strings.Replace(reply, tt.old, tt.new, 1)
			}
			if status == http.StatusConflict {
				reply = `{"error":"idempotency_conflict"}`
			}
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				const path = "/v2/projects/project-a/plans/3/issues/Docs_2/run-requests/dispatch-once"
				if r.Method != http.MethodPut || r.URL.RequestURI() != path || r.Header.Get("Authorization") != "Bearer fixture" {
					t.Errorf("unexpected delegation request %s %s", r.Method, r.URL.RequestURI())
				}
				body, err := io.ReadAll(r.Body)
				if err != nil || strings.TrimSpace(string(body)) != fmt.Sprintf(`{"digest":%q}`, request.Digest) {
					t.Errorf("request body = %s, error = %v", body, err)
				}
				w.WriteHeader(status)
				fmt.Fprint(w, reply)
			}))
			defer s.Close()
			c := Client{Addr: strings.TrimPrefix(s.URL, "http://"), Token: "fixture"}
			got, err := c.DelegateWorkflowRun(t.Context(), want.ProjectID, request)
			if err != tt.wantError {
				t.Fatalf("DelegateWorkflowRun() error = %v, want %v", err, tt.wantError)
			}
			expected := want
			if tt.old == string(upstream) && tt.new == "" {
				expected.UpstreamDeliveries = []domain.WorkflowUpstreamDelivery{}
			}
			if err != nil {
				expected = domain.WorkflowRunReceipt{}
			}
			if !reflect.DeepEqual(got, expected) {
				t.Fatalf("receipt = %+v, want %+v", got, expected)
			}
		})
	}
}
