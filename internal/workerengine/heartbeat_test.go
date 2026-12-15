package workerengine

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
)

func TestHeartbeatConfirmsAttemptBeforeWork(t *testing.T) {
	execute := domain.WorkflowStartRequest{
		RunID: "run_" + domain.Hash([]byte("execute")), Attempt: 1, Revision: 2,
		Digest: domain.Hash([]byte("plan")), Harness: "fixture", BaseCommit: strings.Repeat("a", 40),
	}
	review := domain.WorkflowReviewStartRequest{BaseCommit: execute.BaseCommit, Claim: domain.WorkflowReviewClaimRequest{
		RunID: "run_" + domain.Hash([]byte("review")), Attempt: 2, Revision: execute.Revision,
		Digest: execute.Digest, Harness: execute.Harness, DeliveryID: "candidate", DeliveryDigest: domain.Hash(nil),
	}}
	const project = "fixture"
	mux := http.NewServeMux()
	mux.HandleFunc("PUT /v2/projects/fixture/runs/"+execute.RunID+"/attempts/1/heartbeat", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(domain.WorkflowHeartbeatReceipt{
			WorkflowStartReceipt: domain.WorkflowStartReceipt{
				ProjectID: project, PlanRevision: execute.Revision, PlanDigest: execute.Digest,
				IssueID: "issue_" + domain.Hash(nil), RunID: execute.RunID, Attempt: execute.Attempt,
				Harness: execute.Harness, BaseCommit: execute.BaseCommit, Status: "running",
			},
			LastHeartbeatAt: time.Now(),
		})
	})
	mux.HandleFunc("PUT /v2/projects/fixture/runs/"+review.Claim.RunID+"/attempts/2/review-heartbeat", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		json.NewEncoder(w).Encode(map[string]domain.Fault{"error": domain.WrongState})
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	device, err := client.NewDeviceClient(server.URL, domain.Hash([]byte("fixture")))
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	work := func(context.Context) error { calls++; return nil }
	if err := RunExecuteWithHeartbeat(t.Context(), device, project, execute, work); err != nil || calls != 1 {
		t.Fatal("live execute", calls, err)
	}
	if err := RunReviewWithHeartbeat(t.Context(), device, project, review, work); err != domain.WrongState || calls != 1 {
		t.Fatal("lost review", calls, err)
	}
}

func TestHeartbeatSerialAndJoinedOnReturn(t *testing.T) {
	for _, tc := range []struct{ reply, workErr, want error }{
		{client.ErrNoReply, nil, nil},
		{client.ErrNoReply, domain.BadArtifact, domain.BadArtifact},
		{domain.Denied, nil, domain.Denied},
	} {
		synctest.Test(t, func(t *testing.T) {
			calls := 0
			blocked := make(chan struct{})
			stopped := false
			err := runWithHeartbeat(t.Context(), func(ctx context.Context) error {
				calls++
				if calls == 3 {
					close(blocked)
					<-ctx.Done()
					stopped = true
					return tc.reply
				}
				return nil
			}, func(context.Context) error {
				<-blocked
				time.Sleep(2 * heartbeatInterval)
				return tc.workErr
			})
			if err != tc.want || calls != 3 || !stopped {
				t.Fatal("unfinished or overlapping heartbeat, or lost work error", calls, stopped, err)
			}
		})
	}
}

func TestHeartbeatLossCancelsWorkWithoutRetry(t *testing.T) {
	for _, loss := range []error{domain.Stale, domain.InvalidDeviceTicket, domain.WrongState, client.ErrNoReply} {
		synctest.Test(t, func(t *testing.T) {
			calls := 0
			err := runWithHeartbeat(t.Context(), func(context.Context) error {
				calls++
				if calls == 1 {
					return nil
				}
				return loss
			}, func(ctx context.Context) error {
				<-ctx.Done()
				if context.Cause(ctx) != loss {
					t.Fatal("lost cancellation cause", context.Cause(ctx))
				}
				return ctx.Err()
			})
			if err != loss || calls != 2 {
				t.Fatal("lost heartbeat failure or retried", loss, calls, err)
			}
		})
	}
}

func TestHeartbeatParentDeadlineStopsInFlightRequest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), heartbeatInterval+time.Second)
		defer cancel()
		calls := 0
		beat := func(ctx context.Context) error {
			calls++
			if calls == 1 {
				return nil
			}
			<-ctx.Done()
			return client.ErrNoReply
		}
		work := func(ctx context.Context) error { <-ctx.Done(); return nil }
		if err := runWithHeartbeat(ctx, beat, work); err != context.DeadlineExceeded || calls != 2 {
			t.Fatal("deadline masked", calls, err)
		}
		if err := runWithHeartbeat(ctx, beat, beat); err != context.DeadlineExceeded || calls != 2 {
			t.Fatal("expired parent started work", calls, err)
		}
	})
}

func TestHeartbeatCanceledDuringConfirmation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	err := runWithHeartbeat(ctx, func(context.Context) error {
		cancel()
		return client.ErrNoReply
	}, func(context.Context) error {
		t.Fatal("started after cancellation")
		return nil
	})
	if err != context.Canceled {
		t.Fatal("cancellation masked", err)
	}
}
