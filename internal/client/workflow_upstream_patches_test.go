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

	"github.com/16deng/bean-agent/internal/domain"
)

func TestWorkflowExecuteUpstreamPatchesExactReply(t *testing.T) {
	ticket := domain.Hash([]byte("synthetic device"))
	const projectID = "project-a"
	request := domain.WorkflowStartRequest{
		RunID: "run_" + domain.Hash([]byte("run")), Attempt: 2, Revision: 3, Digest: domain.Hash([]byte("plan")),
		Harness: "fixture", BaseCommit: strings.Repeat("a", 40),
	}
	encode := func(v any) string {
		t.Helper()
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	patch := func(key, text string) domain.WorkflowUpstreamPatch {
		return domain.WorkflowUpstreamPatch{
			WorkflowUpstreamDelivery: domain.WorkflowUpstreamDelivery{
				IssueKey: key, DeliveryID: "delivery-" + key, Digest: domain.Hash([]byte(key)),
			},
			PatchSHA: domain.Hash([]byte(text)), PatchText: text,
		}
	}
	expectedBody := encode(request) + "\n"
	first, second := patch("first", "line\n🪴\n"), patch("second", "")
	want := []domain.WorkflowUpstreamPatch{first, second}
	scope := fmt.Sprintf(`{"project_id":"project-a","plan_revision":3,"plan_digest":%q,"run_id":%q,"attempt":2,"harness":"fixture","base_commit":%q,"upstream_patches":`,
		request.Digest, request.RunID, request.BaseCommit)
	exact := scope + encode(want) + "}"
	change := func(from, to string) string {
		t.Helper()
		if !strings.Contains(exact, from) {
			t.Fatal("missing fixture field")
		}
		return strings.Replace(exact, from, to, 1)
	}
	invalidText := func(s string) string {
		return scope + "[" + strings.Replace(encode(patch("unicode", "\ufffd")), "�", s, 1) + "]}"
	}
	large := []domain.WorkflowUpstreamPatch{patch("a", strings.Repeat("x", maxReply/2)), patch("b", strings.Repeat("y", maxReply/2))}
	oversized := []domain.WorkflowUpstreamPatch{patch("a", strings.Repeat("x", domain.MaxWorkflowDeliveryJSON))}
	tooMany := make([]domain.WorkflowUpstreamPatch, maxWorkflowPatchCount+1)
	for i := range tooMany {
		tooMany[i] = patch(fmt.Sprintf("issue-%d", i), "")
	}
	for _, tc := range []struct {
		name, raw string
		want      []domain.WorkflowUpstreamPatch
	}{
		{"exact", exact, want},
		{"escaped unicode", change("🪴", `\ud83e\udeb4`), want},
		{"empty closure", scope + "[]}", []domain.WorkflowUpstreamPatch{}},
		{"multiple large patches", scope + encode(large) + "}", large},
		{"oversized item", scope + encode(oversized) + "}", nil},
		{"too many patches", scope + encode(tooMany) + "}", nil},
		{"wrong project", change("project-a", "project-b"), nil},
		{"wrong plan", change(request.Digest, domain.Hash([]byte("other"))), nil},
		{"wrong run", change(request.RunID, "run_"+domain.Hash([]byte("other"))), nil},
		{"wrong attempt", change(`"attempt":2`, `"attempt":1`), nil},
		{"wrong harness", change("fixture", "other"), nil},
		{"wrong base", change(request.BaseCommit, strings.Repeat("b", 40)), nil},
		{"duplicate scope", change(`"attempt":2`, `"attempt":2,"attempt":2`), nil},
		{"extra field", change(`"attempt":2`, `"attempt":2,"knowledge":"extra"`), nil},
		{"null list", scope + "null}", nil},
		{"duplicate issue", change(`"issue_key":"second"`, `"issue_key":"first"`), nil},
		{"duplicate delivery", change("delivery-second", "delivery-first"), nil},
		{"invalid issue", change(`"issue_key":"first"`, `"issue_key":".."`), nil},
		{"invalid delivery", change("delivery-first", "../other"), nil},
		{"invalid delivery digest", change(second.Digest, "invalid"), nil},
		{"wrong patch digest", change(second.PatchSHA, first.PatchSHA), nil},
		{"changed text", change(`"patch_text":""`, `"patch_text":"different"`), nil},
		{"null text", change(`"patch_text":""`, `"patch_text":null`), nil},
		{"duplicate text", change(`"patch_text":""`, `"patch_text":"","patch_text":""`), nil},
		{"nested disclosure", change(`"patch_text":""`, `"patch_text":"","summary":"extra"`), nil},
		{"malformed unicode", invalidText(`\ud800`), nil},
		{"invalid utf8", invalidText("\xff"), nil},
		{"embedded NUL", scope + encode([]domain.WorkflowUpstreamPatch{patch("nul", "\x00")}) + "}", nil},
		{"truncated", exact[:len(exact)-3], nil},
		{"trailing value", exact + "{}", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				path := fmt.Sprintf("/v2/projects/%s/runs/%s/attempts/%d/execute-upstream-patches", projectID, request.RunID, request.Attempt)
				body, err := io.ReadAll(r.Body)
				if err != nil || r.Method != http.MethodPost || r.URL.RequestURI() != path ||
					r.Header.Get("Authorization") != "Device "+ticket || string(body) != expectedBody {
					t.Error("incorrect upstream Device request")
				}
				_, _ = io.WriteString(w, tc.raw)
			}))
			defer server.Close()
			device, err := NewDeviceClient(server.URL, ticket)
			if err != nil {
				t.Fatal(err)
			}
			got, err := device.ReadWorkflowExecuteUpstreamPatches(t.Context(), projectID, request)
			if tc.want == nil {
				if err != invalidReply || got != nil {
					t.Fatalf("invalid reply returned %d patches and %v", len(got), err)
				}
			} else if err != nil || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("valid reply returned %d patches, want %d (%v)", len(got), len(tc.want), err)
			}
		})
	}
}
