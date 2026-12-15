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

	"github.com/16deng/bean-agent/internal/domain"
)

func reviewClaimReceiptFixture() (domain.WorkflowReviewClaimRequest, domain.WorkflowReviewClaimReceipt) {
	targetRunID := "run_" + domain.Hash([]byte("execute fixture"))
	deliveryID, _ := (domain.WorkflowExecuteCompletion{RunID: targetRunID}).EvidenceIDs()
	request := domain.WorkflowReviewClaimRequest{
		RunID: "run_" + domain.Hash([]byte("review fixture")), Attempt: 4, Revision: 3,
		Digest: domain.Hash([]byte("plan fixture")), Harness: "review-fixture", DeliveryID: deliveryID,
		DeliveryDigest: domain.Hash([]byte("target delivery fixture")),
	}
	return request, domain.WorkflowReviewClaimReceipt{
		WorkflowClaimReceipt: domain.WorkflowClaimReceipt{
			ProjectID: "project-a", PlanRevision: request.Revision, PlanDigest: request.Digest, RunID: request.RunID, Attempt: request.Attempt,
			IssueID: "issue_" + domain.Hash([]byte("issue fixture")), IssueKey: "target", Kind: "review", Status: "claimed",
			Device: "review-device", Generation: domain.Hash([]byte("public generation fixture")), Harness: request.Harness,
			BaseCommit: strings.Repeat("a", 40), WritePaths: []string{},
			UpstreamDeliveries: []domain.WorkflowUpstreamDelivery{{IssueKey: "source", DeliveryID: "accepted-input", Digest: domain.Hash([]byte("upstream fixture"))}},
		},
		TargetDeliveryID: request.DeliveryID, TargetDeliveryDigest: request.DeliveryDigest, TargetRunID: targetRunID, TargetAttempt: 3,
	}
}

func TestClaimWorkflowReviewVerifiesTheReceipt(t *testing.T) {
	request, want := reviewClaimReceiptFixture()
	ticket := domain.Hash([]byte("synthetic ticket"))
	encoded, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	pin, err := json.Marshal(want.UpstreamDeliveries[0])
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name     string
		old, new string
	}{
		{name: "read-only exact receipt"},
		{name: "different review Run", old: request.RunID, new: "run_" + domain.Hash(nil)},
		{name: "different review attempt", old: `"attempt":4`, new: `"attempt":5`},
		{name: "different project", old: want.ProjectID, new: "project-b"},
		{name: "different plan revision", old: `"plan_revision":3`, new: `"plan_revision":4`},
		{name: "different plan digest", old: request.Digest, new: domain.Hash(nil)},
		{name: "wrong Issue ID", old: want.IssueID, new: "issue_bad"},
		{name: "wrong kind", old: `"kind":"review"`, new: `"kind":"execute"`},
		{name: "wrong state", old: `"status":"claimed"`, new: `"status":"running"`},
		{name: "different Harness", old: `"harness":"review-fixture"`, new: `"harness":"other"`},
		{name: "mismatched target Run", old: want.TargetRunID, new: "run_" + domain.Hash(nil)},
		{name: "mismatched target attempt", old: `"target_attempt":3`, new: `"target_attempt":2`},
		{name: "mismatched target ID", old: request.DeliveryID, new: "other-delivery"},
		{name: "mismatched target digest", old: request.DeliveryDigest, new: domain.Hash(nil)},
		{name: "nonempty write scope", old: `"write_paths":[]`, new: `"write_paths":["README.md"]`},
		{name: "null write scope", old: `"write_paths":[]`, new: `"write_paths":null`},
		{name: "missing write scope", old: `"write_paths":[],`},
		{name: "invalid Device", old: want.Device, new: "invalid device"},
		{name: "invalid UTF-8", old: want.Device, new: "bad\xff"},
		{name: "invalid generation", old: want.Generation, new: "invalid"},
		{name: "ticket as Device", old: want.Device, new: ticket},
		{name: "ticket hash as generation", old: want.Generation, new: domain.Hash([]byte(ticket))},
		{name: "invalid pinned digest", old: want.UpstreamDeliveries[0].Digest, new: "invalid"},
		{name: "null upstream scope", old: `[` + string(pin) + `]`, new: `null`},
		{name: "target in pins", old: want.UpstreamDeliveries[0].DeliveryID, new: want.TargetDeliveryID},
		{name: "duplicate upstream pin", old: string(pin), new: string(pin) + `,` + string(pin)},
		{name: "unexpected upstream field", old: `"issue_key":"source"`, new: `"issue_key":"source","role":"other"`},
		{name: "duplicate receipt field", old: `"target_attempt":3`, new: `"target_attempt":3,"target_attempt":3`},
		{name: "unexpected receipt field", old: `"target_attempt":3`, new: `"target_attempt":3,"role":"other"`},
		{name: "trailing JSON", old: `"target_attempt":3}`, new: `"target_attempt":3}{}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			reply := string(encoded)
			if tc.old != "" {
				if !strings.Contains(reply, tc.old) {
					t.Fatalf("receipt does not contain mutation target %q", tc.old)
				}
				reply = strings.Replace(reply, tc.old, tc.new, 1)
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				path := "/v2/projects/project-a/runs/" + request.RunID + "/attempts/4/review-claim"
				if r.Method != http.MethodPut || r.URL.RequestURI() != path || r.Header.Get("Authorization") != "Device "+ticket {
					t.Error("unexpected review claim request method, path or credential scheme")
				}
				body, err := io.ReadAll(r.Body)
				expected := fmt.Sprintf(`{"revision":3,"digest":%q,"harness":%q,"delivery_id":%q,"delivery_digest":%q}`,
					request.Digest, request.Harness, request.DeliveryID, request.DeliveryDigest)
				if err != nil || string(body) != expected+"\n" {
					t.Errorf("unexpected request bytes: %q (%v)", body, err)
				}
				fmt.Fprint(w, reply)
			}))
			defer server.Close()
			device, err := NewDeviceClient(server.URL, ticket)
			if err != nil {
				t.Fatal(err)
			}
			got, err := device.ClaimWorkflowReview(t.Context(), want.ProjectID, request)
			if tc.old == "" {
				if err != nil || !reflect.DeepEqual(got, want) {
					t.Fatalf("ClaimWorkflowReview() = %+v, %v", got, err)
				}
			} else if err != invalidReply || !reflect.DeepEqual(got, domain.WorkflowReviewClaimReceipt{}) {
				t.Fatalf("malformed response produced %+v, %v", got, err)
			}
			if calls.Load() != 1 {
				t.Fatalf("sent %d review claim requests, want one", calls.Load())
			}
		})
	}
}

func TestClaimWorkflowReviewReturnsSafeErrorsWithoutRewind(t *testing.T) {
	request, receipt := reviewClaimReceiptFixture()
	faultBody := func(fault domain.Fault) string { return fmt.Sprintf(`{"error":%q}`, fault) }
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   error
	}{
		{"invalid input", 400, faultBody(domain.Invalid), domain.Invalid},
		{"invalid ticket", 401, faultBody(domain.InvalidDeviceTicket), domain.InvalidDeviceTicket},
		{"denied", 403, faultBody(domain.Denied), domain.Denied},
		{"missing", 404, faultBody(domain.Missing), domain.Missing},
		{"stale", 409, faultBody(domain.Stale), domain.Stale},
		{"wrong state", 409, faultBody(domain.WrongState), domain.WrongState},
		{"bad artifact", 409, faultBody(domain.BadArtifact), domain.BadArtifact},
		{"arbitrary conflict body", 409, `{"error":"private diagnostic"}`, invalidReply},
		{"redirect", 307, `ignored redirect`, invalidReply},
		{"unexpected success", 201, `{}`, invalidReply},
		{"unavailable", 501, faultBody(domain.Unavailable), domain.Unavailable},
		{"arbitrary server error", 500, `{"error":"private diagnostic"}`, invalidReply},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			stub := workflowNoteClient(t, func(w http.ResponseWriter, r *http.Request) {
				calls++
				if r.GetBody != nil {
					t.Error("the review claim body allows automatic rewind")
				}
				if tc.status == http.StatusTemporaryRedirect {
					w.Header().Set("Location", "/never-follow")
				}
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			})
			device := DeviceClient{addr: stub.Addr, ticket: strings.Repeat("a", 64)}
			got, err := device.ClaimWorkflowReview(t.Context(), receipt.ProjectID, request)
			if err != tc.want || !reflect.DeepEqual(got, domain.WorkflowReviewClaimReceipt{}) || calls != 1 {
				t.Fatalf("ClaimWorkflowReview() = %+v, %v after %d calls, want %v after one call", got, err, calls, tc.want)
			}
		})
	}
}

func TestClaimWorkflowReviewDoesNotResendAnIncompleteReply(t *testing.T) {
	request, receipt := reviewClaimReceiptFixture()
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Length", "1000")
		fmt.Fprint(w, "{")
	}))
	defer server.Close()
	device, err := NewDeviceClient(server.URL, strings.Repeat("a", 64))
	if err != nil {
		t.Fatal(err)
	}
	bad := request
	bad.Attempt = 1
	if _, err := device.ClaimWorkflowReview(t.Context(), receipt.ProjectID, bad); err != domain.Invalid || calls.Load() != 0 {
		t.Fatalf("invalid input made %d calls and returned %v", calls.Load(), err)
	}
	got, err := device.ClaimWorkflowReview(t.Context(), receipt.ProjectID, request)
	if err != ErrNoReply || !reflect.DeepEqual(got, domain.WorkflowReviewClaimReceipt{}) || calls.Load() != 1 {
		t.Fatalf("incomplete reply produced %+v, %v after %d calls", got, err, calls.Load())
	}
}
