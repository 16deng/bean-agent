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

func reviewStartReceiptFixture() (domain.WorkflowReviewStartRequest, domain.WorkflowReviewStartReceipt) {
	claim, claimed := reviewClaimReceiptFixture()
	request := domain.WorkflowReviewStartRequest{Claim: claim, BaseCommit: claimed.BaseCommit}
	receipt := domain.WorkflowReviewStartReceipt{
		WorkflowStartReceipt: domain.WorkflowStartReceipt{
			ProjectID: claimed.ProjectID, PlanRevision: claim.Revision, PlanDigest: claim.Digest, IssueID: claimed.IssueID,
			RunID: claim.RunID, Attempt: claim.Attempt, Harness: claim.Harness, BaseCommit: claimed.BaseCommit, Status: "running",
		},
		TargetDeliveryID: claimed.TargetDeliveryID, TargetDeliveryDigest: claimed.TargetDeliveryDigest,
		TargetRunID: claimed.TargetRunID, TargetAttempt: claimed.TargetAttempt,
		WritePaths: []string{}, UpstreamDeliveries: claimed.UpstreamDeliveries,
	}
	return request, receipt
}

func TestStartWorkflowReviewValidatesExactReadOnlyReceipt(t *testing.T) {
	request, receipt := reviewStartReceiptFixture()
	claim := request.Claim
	encoded, err := json.Marshal(receipt)
	if err != nil {
		t.Fatal(err)
	}
	pin, err := json.Marshal(receipt.UpstreamDeliveries[0])
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, old, new string
	}{
		{name: "exact read-only receipt"},
		{name: "wrong Git base", old: receipt.BaseCommit, new: strings.Repeat("b", 40)},
		{name: "wrong plan", old: receipt.PlanDigest, new: strings.Repeat("c", 64)},
		{name: "wrong review run", old: receipt.RunID, new: "run_" + domain.Hash(nil)},
		{name: "wrong review attempt", old: `"attempt":4`, new: `"attempt":5`},
		{name: "wrong status", old: `"status":"running"`, new: `"status":"claimed"`},
		{name: "wrong target digest", old: receipt.TargetDeliveryDigest, new: strings.Repeat("d", 64)},
		{name: "wrong target delivery", old: receipt.TargetDeliveryID, new: "different-delivery"},
		{name: "wrong target run", old: receipt.TargetRunID, new: "run_" + domain.Hash(nil)},
		{name: "wrong target attempt", old: `"target_attempt":3`, new: `"target_attempt":2`},
		{name: "write scope", old: `"write_paths":[]`, new: `"write_paths":["README.md"]`},
		{name: "null write scope", old: `"write_paths":[]`, new: `"write_paths":null`},
		{name: "missing upstream scope", old: `,"upstream_deliveries":[` + string(pin) + `]`},
		{name: "null upstream scope", old: `[` + string(pin) + `]`, new: `null`},
		{name: "duplicate pinned delivery", old: string(pin), new: string(pin) + `,` + strings.Replace(string(pin), `"source"`, `"other"`, 1)},
		{name: "target delivery appears in pins", old: receipt.UpstreamDeliveries[0].DeliveryID, new: receipt.TargetDeliveryID},
		{name: "malformed pin", old: `"issue_key":"source"`, new: `"issue_key":"source","extra":true`},
		{name: "invalid UTF-8", old: `"issue_key":"source"`, new: "\"issue_key\":\"bad\xff\""},
		{name: "duplicate receipt field", old: `"target_attempt":3`, new: `"target_attempt":3,"target_attempt":3`},
		{name: "unexpected receipt field", old: `"target_attempt":3`, new: `"target_attempt":3,"last_heartbeat_at":"unexpected"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reply := string(encoded)
			if tc.old != "" {
				if !strings.Contains(reply, tc.old) {
					t.Fatalf("receipt does not contain mutation target %q", tc.old)
				}
				reply = strings.Replace(reply, tc.old, tc.new, 1)
			}
			calls := 0
			ticket := domain.Hash([]byte("review start fixture ticket"))
			stub := workflowNoteClient(t, func(w http.ResponseWriter, r *http.Request) {
				calls++
				path := "/v2/projects/project-a/runs/" + claim.RunID + "/attempts/4/review-start"
				if r.Method != http.MethodPut || r.URL.RequestURI() != path || r.Header.Get("Authorization") != "Device "+ticket || r.GetBody != nil {
					t.Error("unexpected review start method, path, credential scheme or rewind support")
				}
				body, err := io.ReadAll(r.Body)
				want := fmt.Sprintf(`{"revision":3,"digest":%q,"harness":%q,"delivery_id":%q,"delivery_digest":%q,"base_commit":%q}`,
					claim.Digest, claim.Harness, claim.DeliveryID, claim.DeliveryDigest, request.BaseCommit)
				if err != nil || string(body) != want+"\n" {
					t.Errorf("unexpected review start body %q (%v)", body, err)
				}
				fmt.Fprint(w, reply)
			})
			device := DeviceClient{addr: stub.Addr, ticket: ticket}
			got, err := device.StartWorkflowReview(t.Context(), receipt.ProjectID, request)
			if tc.old == "" {
				if err != nil || !reflect.DeepEqual(got, receipt) {
					t.Fatalf("start returned %+v (%v)", got, err)
				}
			} else if err != invalidReply || !reflect.DeepEqual(got, domain.WorkflowReviewStartReceipt{}) {
				t.Fatalf("malformed receipt returned %+v (%v)", got, err)
			}
			if calls != 1 {
				t.Fatalf("sent %d review start calls, want one", calls)
			}
		})
	}
}

func TestStartWorkflowReviewLeavesReplayAfterIncompleteReplyToCaller(t *testing.T) {
	claim, claimed := reviewClaimReceiptFixture()
	request := domain.WorkflowReviewStartRequest{Claim: claim, BaseCommit: claimed.BaseCommit}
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
	invalid := request
	invalid.BaseCommit = "HEAD"
	if _, err := device.StartWorkflowReview(t.Context(), claimed.ProjectID, invalid); err != domain.Invalid || calls.Load() != 0 {
		t.Fatalf("invalid Git base made %d HTTP calls (%v)", calls.Load(), err)
	}
	got, err := device.StartWorkflowReview(t.Context(), claimed.ProjectID, request)
	if err != ErrNoReply || !reflect.DeepEqual(got, domain.WorkflowReviewStartReceipt{}) || calls.Load() != 1 {
		t.Fatalf("incomplete reply returned %+v (%v) after %d calls", got, err, calls.Load())
	}
}
