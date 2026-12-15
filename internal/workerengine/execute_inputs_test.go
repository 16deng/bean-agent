package workerengine

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
)

func TestPrepareExecuteInputs(t *testing.T) {
	ticket := domain.Hash([]byte("synthetic device"))
	req := domain.WorkflowStartRequest{RunID: "run_" + domain.Hash([]byte("run")), Attempt: 2, Revision: 3,
		Digest: domain.Hash([]byte("plan")), Harness: "fixture", BaseCommit: strings.Repeat("a", 40)}
	patch := func(key string) domain.WorkflowUpstreamPatch {
		return domain.WorkflowUpstreamPatch{
			WorkflowUpstreamDelivery: domain.WorkflowUpstreamDelivery{IssueKey: key, DeliveryID: "delivery-" + key, Digest: domain.Hash([]byte(key))},
			PatchText:                key + "\n", PatchSHA: domain.Hash([]byte(key + "\n")),
		}
	}
	root, left, right := patch("root"), patch("left"), patch("right")
	manifest := domain.WorkflowExecuteManifest{
		WorkflowStartReceipt: domain.WorkflowStartReceipt{ProjectID: "project-a", PlanRevision: req.Revision, PlanDigest: req.Digest,
			RunID: req.RunID, IssueID: "issue_" + domain.Hash([]byte("issue")), Attempt: req.Attempt,
			Harness: req.Harness, BaseCommit: req.BaseCommit, Status: "running"},
		IssueKey: "build", Title: "Build", Role: "developer", WritePaths: []string{"src/main.go"},
		ChecksResolved:     domain.WorkflowChecks{{"go", "test", "./src"}},
		UpstreamDeliveries: []domain.WorkflowUpstreamDelivery{right.WorkflowUpstreamDelivery, left.WorkflowUpstreamDelivery},
	}
	empty, changed := manifest, manifest
	empty.UpstreamDeliveries = []domain.WorkflowUpstreamDelivery{}
	changed.WritePaths = []string{"src/other.go"}
	wrongKey, wrongID, wrongDigest := right, right, right
	wrongKey.IssueKey, wrongID.DeliveryID, wrongDigest.Digest = "other", "delivery-other", domain.Hash([]byte("other"))
	ordered := []domain.WorkflowUpstreamPatch{root, left, right}
	reply := func(patches ...domain.WorkflowUpstreamPatch) any {
		return map[string]any{
			"project_id": manifest.ProjectID, "plan_revision": req.Revision, "plan_digest": req.Digest,
			"run_id": req.RunID, "attempt": req.Attempt, "harness": req.Harness,
			"base_commit": req.BaseCommit, "upstream_patches": patches,
		}
	}
	for _, tc := range []struct {
		name    string
		replies []any
		want    ExecuteInputs
		err     error
	}{
		{"no dependencies", []any{empty}, ExecuteInputs{empty, []domain.WorkflowUpstreamPatch{}}, nil},
		{"transitive order", []any{manifest, reply(ordered...), manifest}, ExecuteInputs{manifest, ordered}, nil},
		{"missing direct", []any{manifest, reply(root, right)}, ExecuteInputs{}, domain.BadArtifact},
		{"wrong issue", []any{manifest, reply(root, left, wrongKey)}, ExecuteInputs{}, domain.BadArtifact},
		{"wrong delivery", []any{manifest, reply(root, left, wrongID)}, ExecuteInputs{}, domain.BadArtifact},
		{"wrong digest", []any{manifest, reply(root, left, wrongDigest)}, ExecuteInputs{}, domain.BadArtifact},
		{"self upstream", []any{manifest, reply(patch("build"), left, right)}, ExecuteInputs{}, domain.BadArtifact},
		{"changed scope", []any{manifest, reply(ordered...), changed}, ExecuteInputs{}, domain.BadArtifact},
		{"revoked before patches", []any{manifest, http.StatusUnauthorized}, ExecuteInputs{}, domain.InvalidDeviceTicket},
		{"revoked after patches", []any{manifest, reply(ordered...), http.StatusUnauthorized}, ExecuteInputs{}, domain.InvalidDeviceTicket},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				i := int(calls.Add(1)) - 1
				action := "execute-input-manifest"
				if i == 1 {
					action = "execute-upstream-patches"
				}
				path := fmt.Sprintf("/v2/projects/%s/runs/%s/attempts/%d/%s", manifest.ProjectID, req.RunID, req.Attempt, action)
				var body domain.WorkflowStartRequest
				want := req
				want.RunID, want.Attempt = "", 0
				if i >= len(tc.replies) || r.Method != http.MethodPost || r.URL.RequestURI() != path ||
					r.Header.Get("Authorization") != "Device "+ticket || json.NewDecoder(r.Body).Decode(&body) != nil || body != want {
					t.Error("unexpected request or changed authorization")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if status, ok := tc.replies[i].(int); ok {
					w.WriteHeader(status)
					return
				}
				if err := json.NewEncoder(w).Encode(tc.replies[i]); err != nil {
					t.Error(err)
				}
			}))
			defer server.Close()
			device, err := client.NewDeviceClient(server.URL, ticket)
			if err != nil {
				t.Fatal(err)
			}
			got, err := PrepareExecuteInputs(t.Context(), device, manifest.ProjectID, req)
			if err != tc.err || !reflect.DeepEqual(got, tc.want) || int(calls.Load()) != len(tc.replies) {
				t.Fatalf("unexpected inputs or request count (%d requests, error %v)", calls.Load(), err)
			}
		})
	}
}
