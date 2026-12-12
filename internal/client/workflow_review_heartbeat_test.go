package client

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/16deng/bean-agent/internal/domain"
)

func TestHeartbeatWorkflowReviewVerifiesRunningAssignmentAndTime(t *testing.T) {
	request, started := reviewStartReceiptFixture()
	want := domain.WorkflowReviewHeartbeatReceipt{
		WorkflowReviewStartReceipt: started,
		LastHeartbeatAt:            time.Date(2026, 1, 4, 5, 6, 7, 123456000, time.UTC),
	}
	encoded := workflowNoteJSON(t, want)
	timestamp := workflowNoteJSON(t, want.LastHeartbeatAt)
	field := `"last_heartbeat_at":` + timestamp
	ticket := domain.Hash([]byte("review heartbeat fixture"))
	for _, tc := range []struct {
		name, old, new string
	}{
		{name: "exact timestamp and assignment"},
		{name: "start response without heartbeat", old: "," + field},
		{name: "null timestamp", old: timestamp, new: "null"},
		{name: "zero timestamp", old: timestamp, new: workflowNoteJSON(t, time.Time{})},
		{name: "malformed timestamp", old: timestamp, new: `"yesterday"`},
		{name: "duplicate timestamp", old: field, new: field + "," + field},
		{name: "wrong plan", old: started.PlanDigest, new: domain.Hash(nil)},
		{name: "wrong base", old: started.BaseCommit, new: strings.Repeat("b", 40)},
		{name: "wrong attempt", old: `"attempt":4`, new: `"attempt":5`},
		{name: "lost review", old: `"running"`, new: `"needs_check"`},
		{name: "different harness", old: started.Harness, new: "unverified"},
		{name: "different target", old: started.TargetDeliveryDigest, new: domain.Hash(nil)},
		{name: "different execution", old: started.TargetRunID, new: "run_" + domain.Hash(nil)},
		{name: "write scope", old: `"write_paths":[]`, new: `"write_paths":["target.txt"]`},
		{name: "target as upstream", old: started.UpstreamDeliveries[0].DeliveryID, new: started.TargetDeliveryID},
		{name: "unknown field", old: field, new: field + `,"extra":true`},
		{name: "trailing JSON", old: field + "}", new: field + "}{}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reply := encoded
			if tc.old != "" {
				reply = strings.Replace(encoded, tc.old, tc.new, 1)
				if reply == encoded {
					t.Fatal("missing response mutation")
				}
			}
			calls := 0
			stub := workflowNoteClient(t, func(w http.ResponseWriter, r *http.Request) {
				calls++
				path := "/v2/projects/project-a/runs/" + started.RunID + "/attempts/4/review-heartbeat"
				if r.Method != http.MethodPut || r.URL.RequestURI() != path || r.Header.Get("Authorization") != "Device "+ticket || r.GetBody != nil {
					t.Error("unexpected review heartbeat method, route, credential scheme or rewind support")
				}
				body, err := io.ReadAll(r.Body)
				if err != nil || string(body) != workflowNoteJSON(t, request)+"\n" {
					t.Error("heartbeat did not submit the exact review start request")
				}
				fmt.Fprint(w, reply)
			})
			device := DeviceClient{addr: stub.Addr, ticket: ticket}
			got, err := device.HeartbeatWorkflowReview(t.Context(), started.ProjectID, request)
			if tc.old == "" {
				if err != nil || !reflect.DeepEqual(got, want) {
					t.Fatalf("heartbeat returned %+v (%v)", got, err)
				}
			} else if err != invalidReply || !reflect.DeepEqual(got, domain.WorkflowReviewHeartbeatReceipt{}) {
				t.Fatalf("malformed heartbeat returned %+v (%v)", got, err)
			}
			if calls != 1 {
				t.Fatalf("sent %d review heartbeats, want one", calls)
			}
		})
	}
}

func TestHeartbeatWorkflowReviewDoesNotResendIncompleteReply(t *testing.T) {
	request, started := reviewStartReceiptFixture()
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
	bad.Claim.DeliveryDigest = ""
	if _, err := device.HeartbeatWorkflowReview(t.Context(), started.ProjectID, bad); err != domain.Invalid || calls.Load() != 0 {
		t.Fatalf("invalid review made %d calls (%v)", calls.Load(), err)
	}
	got, err := device.HeartbeatWorkflowReview(t.Context(), started.ProjectID, request)
	if err != ErrNoReply || !reflect.DeepEqual(got, domain.WorkflowReviewHeartbeatReceipt{}) || calls.Load() != 1 {
		t.Fatalf("incomplete heartbeat returned %+v (%v) after %d calls", got, err, calls.Load())
	}
}
