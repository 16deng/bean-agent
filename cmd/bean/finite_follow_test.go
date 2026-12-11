//go:build linux || darwin

package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"reflect"
	"strconv"
	"sync/atomic"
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
	const thread = "/v1/threads/ledger"
	const claim = thread + "/follow-claim"
	eventsRead := make(chan struct{}, 1)
	claimsAnswered := make(chan struct{}, 1)
	var claimCount atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case thread + "/events":
			select {
			case eventsRead <- struct{}{}:
			default:
			}
		case claim:
			claimCount.Add(1)
		}
		handler.ServeHTTP(w, r)
		if r.URL.Path == claim {
			select {
			case claimsAnswered <- struct{}{}:
			default:
			}
		}
	}))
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
	wrongRun := domain.FollowClaimInput{Revision: 1, ExpectedEpoch: term.Epoch, ExpectedRun: other.Run}
	refuse(owner, "POST", claim, in, domain.Denied)
	refuse(worker, "POST", claim, in, domain.Denied)
	refuse(next, "POST", claim, map[string]any{"revision": 1, "expected_epoch": term.Epoch, "idle": true}, domain.Invalid)
	refuse(next, "POST", claim, wrongRun, domain.Stale)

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

	idle := domain.FollowObservation{Main: term, Idle: domain.FollowTrue, Draft: domain.FollowFalse,
		Queued: domain.FollowFalse, HumanHeld: domain.FollowFalse, Paused: domain.FollowFalse}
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
	for _, tc := range []struct {
		name  string
		apply func(*domain.FollowObservation)
	}{
		{"busy", func(o *domain.FollowObservation) { o.Idle = domain.FollowFalse }},
		{"draft", func(o *domain.FollowObservation) { o.Draft = domain.FollowTrue }},
		{"queued input", func(o *domain.FollowObservation) { o.Queued = domain.FollowTrue }},
		{"human takeover", func(o *domain.FollowObservation) { o.HumanHeld = domain.FollowTrue }},
		{"paused", func(o *domain.FollowObservation) { o.Paused = domain.FollowTrue }},
		{"unknown", func(o *domain.FollowObservation) { o.Idle = domain.FollowUnknown }},
	} {
		sample := idle
		tc.apply(&sample)
		observer.Publish(sample)
		if got := tick(); !errors.Is(got.err, domain.FollowObservationBlocked) {
			t.Fatalf("%s observation was not refused: %v", tc.name, got.err)
		}
	}
	observer.Publish(idle)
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
	refuse(next, "POST", claim, wrongRun, domain.Stale)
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
		return domain.FollowClaimInput{Revision: revision, ExpectedEpoch: term.Epoch, ExpectedRun: delivery.Run}
	}
	uncertain := approveAndSelect(2)
	finish(uncertain.ExpectedRun)
	var lostRun domain.Delivery
	call(next, "POST", "/v1/runs", domain.Selection{Revision: 2, Digest: spec.Digest()}, &lostRun)
	lostPath := fmt.Sprintf("/v1/runs/%d", lostRun.Run)
	var lostWork domain.Work
	call(worker, "POST", lostPath+"/claim", nil, &lostWork)
	call(worker, "POST", lostPath+"/start", map[string]string{"sha256": lostWork.InputHash}, nil)
	call(owner, "PUT", lostPath+"/attempts/"+lostWork.Attempt+"/lost", nil, nil)
	observer.Publish(idle)
	refuse(next, "POST", claim, uncertain, domain.FollowBlocked)

	expired := approveAndSelect(3)
	finish(expired.ExpectedRun)
	// Set the fixture's clock boundary without sleeping through a real approval window.
	if _, err := store.Pool.Exec(ctx, "UPDATE bean_review_specs SET approved_at=clock_timestamp()-interval '301 seconds' WHERE revision=3"); err != nil {
		t.Fatal(err)
	}
	observer.Publish(idle)
	refuse(next, "POST", claim, expired, domain.FollowBlocked)
	if err := store.Pool.QueryRow(ctx, "SELECT count(*) FROM bean_follow_receipts").Scan(&count); err != nil || count != 1 {
		t.Fatalf("uncertain or expired follow spent a slot, count %d, error %v", count, err)
	}
	// A real CLI process starts with an unrelated delivery already in the feed.
	// It waits for revision 4's selected delivery before issuing any claim.
	watch := approveAndSelect(4)
	prog, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	watchCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	command := func() *exec.Cmd {
		cmd := exec.CommandContext(watchCtx, prog, "follow-watch", strconv.Itoa(watch.Revision),
			strconv.Itoa(watch.ExpectedRun), strconv.Itoa(watch.ExpectedEpoch))
		cmd.Env = []string{"BEAN_TEST_CLI=1", "BEAN_ADDR=" + next.Addr, "BEAN_TOKEN=" + nextKey}
		return cmd
	}
	claimsBefore := claimCount.Load()
	select {
	case <-claimsAnswered:
	default:
	}
	observer.Invalidate()
	watchResult := make(chan result, 1)
	go func() {
		var res result
		var raw []byte
		raw, res.err = command().Output()
		if res.err == nil {
			res.err = json.Unmarshal(raw, &res.receipt)
		}
		watchResult <- res
	}()
	select {
	case <-eventsRead:
	case <-watchCtx.Done():
		t.Fatal(watchCtx.Err())
	}
	// Let the watcher process one page that has no selected delivery.
	select {
	case <-eventsRead:
	case <-watchCtx.Done():
		t.Fatal(watchCtx.Err())
	}
	if claimCount.Load() != claimsBefore {
		t.Fatal("follow watcher tried to claim without an event for its selected Run")
	}
	observed := finish(watch.ExpectedRun)
	select {
	case <-claimsAnswered:
	case <-watchCtx.Done():
		t.Fatal(watchCtx.Err())
	}
	if err := store.Pool.QueryRow(ctx, "SELECT count(*) FROM bean_follow_receipts WHERE revision=4").Scan(&count); err != nil || count != 0 {
		t.Fatalf("watcher persisted a receipt without a trusted observation: %d %v", count, err)
	}
	observer.Publish(idle)
	select {
	case watched := <-watchResult:
		if watched.err != nil || watched.receipt.Replayed || watched.receipt.Run != watch.ExpectedRun ||
			watched.receipt.Attempt != observed.Attempt || watched.receipt.CandidateDigest != expectedHash {
			t.Fatalf("unexpected watcher receipt: %+v %v", watched.receipt, watched.err)
		}
		observer.Invalidate()
		raw, err := command().Output()
		var again domain.FollowResult
		if err != nil || json.Unmarshal(raw, &again) != nil || !again.Replayed ||
			!reflect.DeepEqual(watched.receipt.FollowReceipt, again.FollowReceipt) {
			t.Fatalf("fresh watch did not return the same receipt: %s %v", raw, err)
		}
	case <-watchCtx.Done():
		t.Fatal(watchCtx.Err())
	}
	if err := store.Pool.QueryRow(ctx, "SELECT count(*) FROM bean_follow_receipts WHERE revision=4").Scan(&count); err != nil || count != 1 {
		t.Fatalf("watcher persisted %d receipts: %v", count, err)
	}
	t.Log("real PostgreSQL and HTTP verified one selected delivery from an independent event-driven CLI process using a synthetic observer; restart replay retained the same receipt")
}
