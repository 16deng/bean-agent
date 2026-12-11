//go:build linux || darwin

package main

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/control"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/project"
	"github.com/16deng/bean-agent/internal/store/postgres"
)

func TestFiniteFollowPostgres(t *testing.T) {
	ctx := t.Context()
	store, err := postgres.Open(ctx, database(t))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	root := t.TempDir()
	put(t, root, domain.Report, before)
	host, err := project.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()
	if err := store.Bind(ctx, host); err != nil {
		t.Fatal(err)
	}

	observer, err := postgres.NewFollowObserver("fixture-observer")
	if err != nil {
		t.Fatal(err)
	}
	key := func() string { return rand.Text() + rand.Text() }
	ownerKey, bootstrapKey, workerKey, nextKey := key(), key(), key(), key()
	handler, err := control.NewWithFollowObserver(store, ownerKey, bootstrapKey, workerKey, host, observer)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	defer server.Close()
	credential := func(token string) client.Client {
		return client.Client{Addr: server.Listener.Addr().String(), Token: token}
	}
	owner, bootstrap, worker, next := credential(ownerKey), credential(bootstrapKey), credential(workerKey), credential(nextKey)
	call := func(c client.Client, method, path string, body, out any) {
		t.Helper()
		if out == nil {
			var ignored json.RawMessage
			out = &ignored
		}
		if err := c.Value(ctx, method, path, body, out); err != nil {
			t.Fatalf("%s %s failed: %v", method, path, err)
		}
	}
	refuse := func(c client.Client, method, path string, body any, want domain.Fault) {
		t.Helper()
		if _, err := c.Call(ctx, method, path, body); !errors.Is(err, want) {
			t.Fatalf("%s %s wanted %s, got %v", method, path, want, err)
		}
	}
	const thread = "/v1/threads/ledger"
	const claim = thread + "/follow-claim"
	const selectRun = thread + "/follow-selections/1"
	var plan domain.Plan
	spec := domain.Spec{
		Path: domain.Report, Operation: domain.FirstLine, Title: "三月账本导出",
		Acceptor: "main", Output: domain.VersionPath, Follow: domain.FollowVerifyDeliveredOnce,
	}
	call(bootstrap, "POST", "/v1/plans/ledger/revisions", domain.DraftInput{Spec: spec}, &plan)
	if plan.Digest != spec.Digest() || plan.Spec != spec {
		t.Fatal("the draft did not bind the finite policy in its exact digest")
	}
	call(owner, "POST", "/v1/plans/ledger/revisions/1/approve", map[string]string{"sha256": plan.Digest}, nil)
	var other, chosen domain.Delivery
	request := domain.Selection{Revision: plan.Revision, Digest: plan.Digest}
	call(bootstrap, "PUT", thread+"/run-requests/first", request, &other)
	call(bootstrap, "PUT", thread+"/run-requests/selected", request, &chosen)
	selection := domain.FollowSelectionInput{Digest: plan.Digest, Run: chosen.Run}
	refuse(bootstrap, "PUT", selectRun, selection, domain.Denied)
	call(owner, "PUT", selectRun, selection, nil)
	refuse(owner, "PUT", selectRun,
		domain.FollowSelectionInput{Digest: plan.Digest, Run: other.Run}, domain.KeyConflict)
	refuse(bootstrap, "POST", claim, domain.FollowClaimInput{Revision: 1, ExpectedEpoch: 1}, domain.FollowBlocked)

	var term domain.Coordinator
	call(owner, "POST", thread+"/main", domain.MainHandoff{
		ExpectedEpoch: 1, Name: "fixture-main", Digest: domain.Hash([]byte(nextKey)),
	}, &term)
	in := domain.FollowClaimInput{Revision: 1, ExpectedEpoch: term.Epoch}
	refuse(owner, "POST", claim, in, domain.Denied)
	refuse(worker, "POST", claim, in, domain.Denied)
	refuse(next, "POST", claim, map[string]any{"revision": 1, "expected_epoch": term.Epoch, "idle": true}, domain.Invalid)

	finish := func(run int) domain.Work {
		t.Helper()
		var work domain.Work
		path := fmt.Sprintf("/v1/runs/%d", run)
		call(worker, "POST", path+"/claim", nil, &work)
		call(worker, "POST", path+"/start", map[string]string{"sha256": work.InputHash}, nil)
		call(worker, "POST", path+"/complete", map[string][]byte{"candidate": []byte(after)}, nil)
		return work
	}
	finish(other.Run)
	refuse(next, "POST", claim, in, domain.FollowBlocked)
	work := finish(chosen.Run)
	refuse(next, "POST", claim, in, domain.FollowObservationBlocked)
	var stateBefore, stateAfter map[string]any
	call(owner, "GET", thread, nil, &stateBefore)

	busy := domain.FollowObservation{Main: term, Idle: domain.FollowTrue, Draft: domain.FollowTrue,
		Queued: domain.FollowFalse, HumanHeld: domain.FollowFalse, Paused: domain.FollowFalse}
	observer.Publish(busy)
	type response struct {
		domain.FollowReceipt
		Replayed bool `json:"replayed"`
	}
	type result struct {
		receipt response
		err     error
	}
	results, advance := make(chan result, 1), make(chan struct{}, 1)
	stop := make(chan struct{})
	defer close(stop)
	// A bounded fixture consumer advances when its observation layer gets a
	// new sample. It invokes the real service and sends no idle flags.
	go func() {
		for {
			select {
			case <-stop:
				return
			case <-advance:
			}
			var r response
			err := next.Value(ctx, "POST", claim, in, &r)
			results <- result{r, err}
		}
	}()
	tick := func() result {
		t.Helper()
		advance <- struct{}{}
		select {
		case result := <-results:
			return result
		case <-time.After(5 * time.Second):
			t.Fatal("finite follow consumer did not complete")
			return result{}
		}
	}
	if got := tick(); !errors.Is(got.err, domain.FollowObservationBlocked) {
		t.Fatalf("busy observation was not refused: %v", got.err)
	}
	busy.Draft = domain.FollowFalse
	observer.Publish(busy)
	got := tick()
	if got.err != nil || got.receipt.Replayed || got.receipt.Phase != "verified" ||
		got.receipt.Run != chosen.Run || got.receipt.Attempt != work.Attempt ||
		got.receipt.PlanDigest != plan.Digest || got.receipt.CandidateDigest != expectedHash ||
		got.receipt.MainEpoch != term.Epoch || got.receipt.ObservationSource != "fixture-observer" {
		t.Fatalf("unexpected finite follow receipt: %v %v", got.receipt, got.err)
	}
	observer.Invalidate()
	replay := tick()
	if replay.err != nil || !replay.receipt.Replayed || !reflect.DeepEqual(replay.receipt.FollowReceipt, got.receipt.FollowReceipt) {
		t.Fatal("replay did not return the original receipt")
	}
	refuse(next, "POST", claim, domain.FollowClaimInput{Revision: 1, ExpectedEpoch: 1}, domain.Stale)
	var count int
	if err := store.Pool.QueryRow(ctx, "SELECT count(*) FROM bean_follow_receipts").Scan(&count); err != nil || count != 1 {
		t.Fatalf("want one finite follow receipt, got %d: %v", count, err)
	}
	call(owner, "GET", thread, nil, &stateAfter)
	if !reflect.DeepEqual(stateBefore, stateAfter) {
		t.Fatal("finite follow changed discussion events or created a run")
	}
	fileIs(t, root, domain.Report, before)

	approveAndSelect := func(revision int) domain.FollowClaimInput {
		t.Helper()
		var draft domain.Plan
		path := fmt.Sprintf("/v1/plans/ledger/revisions/%d/approve", revision)
		call(next, "POST", "/v1/plans/ledger/revisions", domain.DraftInput{Spec: spec}, &draft)
		if draft.Revision != revision {
			t.Fatal("unexpected fixture revision")
		}
		call(owner, "POST", path, map[string]string{"sha256": draft.Digest}, nil)
		var delivery domain.Delivery
		call(next, "POST", "/v1/runs", domain.Selection{Revision: revision, Digest: draft.Digest}, &delivery)
		call(owner, "PUT", fmt.Sprintf("%s/follow-selections/%d", thread, revision),
			domain.FollowSelectionInput{Digest: draft.Digest, Run: delivery.Run}, nil)
		finish(delivery.Run)
		return domain.FollowClaimInput{Revision: revision, ExpectedEpoch: term.Epoch}
	}
	uncertain := approveAndSelect(2)
	var lostRun domain.Delivery
	call(next, "POST", "/v1/runs", domain.Selection{Revision: 2, Digest: spec.Digest()}, &lostRun)
	lostPath := fmt.Sprintf("/v1/runs/%d", lostRun.Run)
	var lostWork domain.Work
	call(worker, "POST", lostPath+"/claim", nil, &lostWork)
	call(worker, "POST", lostPath+"/start", map[string]string{"sha256": lostWork.InputHash}, nil)
	call(owner, "PUT", lostPath+"/attempts/"+lostWork.Attempt+"/lost", nil, nil)
	observer.Publish(busy)
	refuse(next, "POST", claim, uncertain, domain.FollowBlocked)

	expired := approveAndSelect(3)
	// Set the fixture's clock boundary without sleeping through a real approval window.
	if _, err := store.Pool.Exec(ctx, "UPDATE bean_review_specs SET approved_at=clock_timestamp()-interval '301 seconds' WHERE revision=3"); err != nil {
		t.Fatal(err)
	}
	observer.Publish(busy)
	refuse(next, "POST", claim, expired, domain.FollowBlocked)
	if err := store.Pool.QueryRow(ctx, "SELECT count(*) FROM bean_follow_receipts").Scan(&count); err != nil || count != 1 {
		t.Fatalf("uncertain or expired follow spent a slot, count %d, error %v", count, err)
	}
	t.Log("real PostgreSQL and HTTP verified one selected delivery using a synthetic observer; replay retained the same receipt")
}
