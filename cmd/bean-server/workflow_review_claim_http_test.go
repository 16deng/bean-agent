package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/control"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/store/postgres"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestRD02WorkflowReviewClaimHTTP(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	owner := client.Client{Addr: f.addr, Token: f.owner}
	origin := "http://" + f.addr
	const projectID, harness = "review-claim-fixture", "isolated-review-fixture"
	base := strings.Repeat("a", 40)
	if _, err := owner.RegisterProject(ctx, domain.ProjectRegistration{ProjectID: projectID, Name: projectID, InitialCommit: base}); err != nil {
		t.Fatal(err)
	}
	spec := domain.WorkflowPlanSpec{
		Goal: "Review the exact current candidate", BaseCommit: base, Acceptor: "owner", Reviewer: "reviewer",
		Issues: []domain.WorkflowIssueSpec{
			{IssueKey: "source", Title: "Prepare upstream input", Role: "developer", WritePaths: []string{"source.txt"}},
			{IssueKey: "target", Title: "Change the target", Role: "developer", WritePaths: []string{"target.txt"}, DependsOn: []string{"source"}},
			{IssueKey: "lost", Title: "Check review loss", Role: "developer", WritePaths: []string{"lost.txt"}},
		},
	}
	approve := func() domain.WorkflowPlan {
		t.Helper()
		plan, err := owner.DraftWorkflowPlan(ctx, projectID, spec)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := owner.ApproveWorkflowPlan(ctx, projectID, plan.Revision, plan.Digest); err != nil {
			t.Fatal(err)
		}
		return plan
	}
	plan := approve()
	pairing, err := client.NewPairing(origin)
	if err != nil {
		t.Fatal(err)
	}
	pair := func(name string) domain.DeviceSession {
		t.Helper()
		code, err := owner.PairDevice(ctx, name, 300)
		if err != nil {
			t.Fatal(err)
		}
		session, err := pairing.Redeem(ctx, code)
		if err != nil {
			t.Fatal(err)
		}
		return session
	}
	executor, reviewer, other := pair("execute-device"), pair("review-device"), pair("other-device")
	pool, err := pgxpool.New(ctx, f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	legacyWorker := strings.Repeat("w", 40)
	store := &postgres.Store{Pool: pool}
	handler, err := control.NewWithWorkflowAdmission(store, f.owner, f.main, legacyWorker, nil, nil,
		func(scope domain.WorkflowClaimScope) bool {
			if scope.ProjectID != projectID || scope.Harness != harness {
				return false
			}
			if scope.Kind == "execute" {
				return scope.Role == "developer" && scope.Device == executor.Device && scope.Generation == executor.Generation
			}
			// Admit the executor's name too, to prove assignment independence is enforced by the Store.
			return scope.Kind == "review" && scope.Role == "reviewer" &&
				(scope.Device == executor.Device || (scope.Device == reviewer.Device && scope.Generation == reviewer.Generation))
		})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	defer server.Close()
	device := func(addr string, session domain.DeviceSession) client.DeviceClient {
		t.Helper()
		d, err := client.NewDeviceClient(addr, session.Ticket)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	executionDevice := device(server.URL, executor)
	reviewDevice := device(server.URL, reviewer)
	queue := func(issue string) (domain.WorkflowRunReceipt, domain.WorkflowReviewReceipt, domain.WorkflowReviewClaimRequest) {
		t.Helper()
		dispatch := domain.WorkflowRunRequest{Revision: plan.Revision, Digest: plan.Digest, IssueKey: issue, IdempotencyKey: "execute"}
		run, err := owner.DelegateWorkflowRun(ctx, projectID, dispatch)
		if err != nil {
			t.Fatal(err)
		}
		claim, err := executionDevice.ClaimWorkflowRun(ctx, projectID, domain.WorkflowClaimRequest{
			RunID: run.RunID, Revision: plan.Revision, Digest: plan.Digest, Harness: harness,
		})
		if err != nil || claim.RunID != run.RunID || claim.Kind != "execute" {
			t.Fatalf("execute claim fixture failed: %+v (%v)", claim, err)
		}
		if _, err := executionDevice.StartWorkflowExecute(ctx, projectID, domain.WorkflowStartRequest{
			RunID: claim.RunID, Attempt: claim.Attempt, Revision: claim.PlanRevision, Digest: claim.PlanDigest,
			Harness: claim.Harness, BaseCommit: claim.BaseCommit,
		}); err != nil {
			t.Fatal(err)
		}
		delivery, err := executionDevice.CompleteWorkflowExecute(ctx, domain.WorkflowExecuteCompletion{
			ProjectID: projectID, PlanRevision: plan.Revision, PlanDigest: plan.Digest, RunID: run.RunID,
			IssueID: run.IssueID, Attempt: run.Attempt, CompletionKey: "execute-delivery",
			WorkflowDeliveryEvidence: domain.WorkflowDeliveryEvidence{Summary: "Delivered " + issue, Checks: []domain.WorkflowCheckResult{}},
		})
		if err != nil {
			t.Fatal(err)
		}
		dispatch.IdempotencyKey = "review"
		review, err := owner.DelegateWorkflowReview(ctx, projectID, domain.WorkflowReviewRequest{
			WorkflowRunRequest: dispatch, DeliveryID: delivery.DeliveryID, DeliveryDigest: delivery.DeliveryDigest,
		})
		if err != nil {
			t.Fatal(err)
		}
		return run, review, domain.WorkflowReviewClaimRequest{
			RunID: review.RunID, Attempt: review.Attempt, Revision: plan.Revision, Digest: plan.Digest,
			Harness: harness, DeliveryID: delivery.DeliveryID, DeliveryDigest: delivery.DeliveryDigest,
		}
	}
	expectHeartbeat := func(d client.DeviceClient, r domain.WorkflowReviewStartRequest, want error) {
		t.Helper()
		got, err := d.HeartbeatWorkflowReview(ctx, projectID, r)
		if !errors.Is(err, want) || !reflect.DeepEqual(got, domain.WorkflowReviewHeartbeatReceipt{}) {
			t.Fatalf("review heartbeat returned %+v and %v, want an empty receipt and %v", got, err, want)
		}
	}
	_, _, expiring := queue("lost")
	lostRequest := domain.WorkflowReviewStartRequest{Claim: expiring, BaseCommit: base}
	if _, err := reviewDevice.ClaimWorkflowReview(ctx, projectID, expiring); err != nil {
		t.Fatal(err)
	}
	if _, err := reviewDevice.StartWorkflowReview(ctx, projectID, lostRequest); err != nil {
		t.Fatal(err)
	}
	var expired time.Time
	if err := pool.QueryRow(ctx, `UPDATE bean_v2_runs SET last_heartbeat_at=statement_timestamp()-interval '3 minutes'
		WHERE run_id=$1 RETURNING last_heartbeat_at`, expiring.RunID).Scan(&expired); err != nil {
		t.Fatal(err)
	}
	lost, err := store.ScanWorkflowLoss(ctx, 2*time.Minute, postgres.MaxWorkflowLossScanBatch)
	if err != nil || len(lost) != 1 || lost[0].RunID != expiring.RunID || !lost[0].LastHeartbeatAt.Equal(expired) {
		t.Fatalf("loss scan returned %+v (%v)", lost, err)
	}
	expectHeartbeat(reviewDevice, lostRequest, domain.WrongState)
	var held time.Time
	if err := pool.QueryRow(ctx, `SELECT r.last_heartbeat_at FROM bean_v2_runs r JOIN bean_v2_issues i USING(issue_id)
		WHERE r.run_id=$1 AND r.status='needs_check' AND i.status='needs_check'`, expiring.RunID).Scan(&held); err != nil || !held.Equal(expired) {
		t.Fatalf("late HTTP heartbeat changed the lost review: %v -> %v (%v)", expired, held, err)
	}

	_, upstreamReview, upstream := queue("source")
	if _, err := reviewDevice.ClaimWorkflowReview(ctx, projectID, upstream); err != nil {
		t.Fatal(err)
	}
	if _, err := reviewDevice.StartWorkflowReview(ctx, projectID, domain.WorkflowReviewStartRequest{Claim: upstream, BaseCommit: base}); err != nil {
		t.Fatal(err)
	}
	if _, err := reviewDevice.CompleteWorkflowReview(ctx, domain.WorkflowReviewCompletion{
		ProjectID: projectID, PlanRevision: plan.Revision, PlanDigest: plan.Digest, IssueID: upstreamReview.IssueID,
		RunID: upstream.RunID, Attempt: upstream.Attempt, DeliveryID: upstream.DeliveryID, DeliveryDigest: upstream.DeliveryDigest,
		CompletionKey: "review-delivery", Verdict: "approved", Reason: "Reviewed the upstream fixture.",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := owner.AcceptWorkflowDelivery(ctx, projectID, upstream.DeliveryID, upstream.DeliveryDigest); err != nil {
		t.Fatal(err)
	}
	execution, review, request := queue("target")
	expect := func(d client.DeviceClient, r domain.WorkflowReviewClaimRequest, want error) {
		t.Helper()
		got, err := d.ClaimWorkflowReview(ctx, projectID, r)
		if !errors.Is(err, want) || !reflect.DeepEqual(got, domain.WorkflowReviewClaimReceipt{}) {
			t.Fatalf("claim returned %+v and %v, want an empty receipt and %v", got, err, want)
		}
	}
	startRequest := domain.WorkflowReviewStartRequest{Claim: request, BaseCommit: base}
	expectStart := func(d client.DeviceClient, r domain.WorkflowReviewStartRequest, want error) {
		t.Helper()
		got, err := d.StartWorkflowReview(ctx, projectID, r)
		if !errors.Is(err, want) || !reflect.DeepEqual(got, domain.WorkflowReviewStartReceipt{}) {
			t.Fatalf("review start returned %+v and %v, want an empty receipt and %v", got, err, want)
		}
	}
	expectStart(device(origin, reviewer), startRequest, domain.Denied)
	expectStart(reviewDevice, startRequest, domain.Denied)
	expectHeartbeat(reviewDevice, startRequest, domain.Denied)
	expect(device(origin, reviewer), request, domain.Denied)
	expect(device(server.URL, other), request, domain.Denied)
	expect(executionDevice, request, domain.Denied)
	if _, err := reviewDevice.ClaimWorkflowRun(ctx, projectID, domain.WorkflowClaimRequest{
		RunID: review.RunID, Revision: plan.Revision, Digest: plan.Digest, Harness: harness,
	}); !errors.Is(err, domain.WrongState) {
		t.Fatalf("execute claim on a review Run: %v", err)
	}
	for _, tc := range []struct {
		mutate func(*domain.WorkflowReviewClaimRequest)
		want   error
	}{
		{func(r *domain.WorkflowReviewClaimRequest) { r.RunID = execution.RunID }, domain.Missing},
		{func(r *domain.WorkflowReviewClaimRequest) { r.Attempt++ }, domain.Missing},
		{func(r *domain.WorkflowReviewClaimRequest) { r.Harness = "unverified" }, domain.Denied},
		{func(r *domain.WorkflowReviewClaimRequest) { r.Digest = strings.Repeat("b", 64) }, domain.Stale},
		{func(r *domain.WorkflowReviewClaimRequest) { r.DeliveryDigest = strings.Repeat("c", 64) }, domain.Stale},
		{func(r *domain.WorkflowReviewClaimRequest) {
			r.DeliveryID, r.DeliveryDigest = upstream.DeliveryID, upstream.DeliveryDigest
		}, domain.Stale},
	} {
		changed := request
		tc.mutate(&changed)
		expect(reviewDevice, changed, tc.want)
	}
	if err := owner.RevokeDevice(ctx, executor.Device, executor.Generation); err != nil {
		t.Fatal(err)
	}
	expect(executionDevice, request, domain.InvalidDeviceTicket)
	repairedExecutor := device(server.URL, pair(executor.Device))
	expect(repairedExecutor, request, domain.Denied)

	pathPrefix := server.URL + "/v2/projects/" + projectID + "/runs/" + request.RunID + "/attempts/"
	path := pathPrefix + fmt.Sprint(request.Attempt) + "/review-claim"
	body, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	expectHTTP := func(url string, body []byte, status int, authorization ...string) {
		t.Helper()
		r, err := http.NewRequestWithContext(ctx, http.MethodPut, url, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("Content-Type", "application/json")
		for _, value := range authorization {
			r.Header.Add("Authorization", value)
		}
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != status {
			t.Fatalf("review request to %s returned HTTP %d, want %d", r.URL.Path, resp.StatusCode, status)
		}
	}
	for _, bearer := range []string{f.owner, f.main, legacyWorker} {
		expectHTTP(path, body, http.StatusForbidden, "Bearer "+bearer)
	}
	authorization := "Device " + reviewer.Ticket
	expectHTTP(path, body, http.StatusUnauthorized)
	expectHTTP(path, body, http.StatusUnauthorized, authorization, authorization)
	for _, segment := range []string{"02", "+2", "%32", "2147483648"} {
		expectHTTP(pathPrefix+segment+"/review-claim", body, http.StatusBadRequest, authorization)
	}
	for _, malformed := range []string{
		string(body[:len(body)-1]) + `,"delivery_id":"another"}`,
		string(body[:len(body)-1]) + `,"\u0064elivery_id":"another"}`,
		string(body[:len(body)-1]) + `,"attempt":2}`,
		string(body[:len(body)-1]) + `,"role":"reviewer"}`,
		strings.Replace(string(body), `"harness":"`+harness+`",`, "", 1),
		strings.Replace(string(body), `"revision":1`, `"revision":null`, 1),
		strings.Replace(string(body), harness, "bad\xff", 1),
		string(body) + `{}`, string(body) + strings.Repeat(" ", 16384), `null`,
	} {
		expectHTTP(path, []byte(malformed), http.StatusBadRequest, authorization)
	}
	var untouched bool
	if err := pool.QueryRow(ctx, `SELECT r.status='queued' AND r.worker_device IS NULL AND r.harness IS NULL
		AND r.last_heartbeat_at IS NULL AND i.status='in_review' AND i.current_delivery_id=$2
		FROM bean_v2_runs r JOIN bean_v2_issues i USING(issue_id) WHERE r.run_id=$1`, request.RunID, request.DeliveryID).
		Scan(&untouched); err != nil || !untouched {
		t.Fatalf("refused HTTP calls changed the queued review: %v (%v)", untouched, err)
	}
	claimed, err := reviewDevice.ClaimWorkflowReview(ctx, projectID, request)
	wantPins := []domain.WorkflowUpstreamDelivery{{IssueKey: "source", DeliveryID: upstream.DeliveryID, Digest: upstream.DeliveryDigest}}
	if err != nil || claimed.TargetRunID != execution.RunID || claimed.TargetAttempt != execution.Attempt ||
		claimed.IssueID != review.IssueID || claimed.TargetDeliveryID != request.DeliveryID || claimed.TargetDeliveryDigest != request.DeliveryDigest ||
		claimed.Device != reviewer.Device || claimed.Generation != reviewer.Generation || claimed.BaseCommit != base ||
		!reflect.DeepEqual(claimed.WritePaths, []string{}) || !reflect.DeepEqual(claimed.UpstreamDeliveries, wantPins) {
		t.Fatalf("HTTP review claim returned %+v (%v)", claimed, err)
	}
	if replay, err := reviewDevice.ClaimWorkflowReview(ctx, projectID, request); err != nil || !reflect.DeepEqual(replay, claimed) {
		t.Fatalf("replayed HTTP review claim: %+v (%v)", replay, err)
	}
	if err := pool.QueryRow(ctx, `SELECT r.status='claimed' AND r.worker_device=$2 AND r.harness=$3
		AND r.last_heartbeat_at IS NULL AND i.status='in_review' AND i.current_delivery_id=$4
		FROM bean_v2_runs r JOIN bean_v2_issues i USING(issue_id) WHERE r.run_id=$1`, request.RunID,
		reviewer.Device+":"+reviewer.Generation, harness, request.DeliveryID).Scan(&untouched); err != nil || !untouched {
		t.Fatalf("review claim changed its issue or start state: %v (%v)", untouched, err)
	}
	expectStart(device(server.URL, other), startRequest, domain.Denied)
	expectHeartbeat(reviewDevice, startRequest, domain.WrongState)
	invalidAssignments := []struct {
		mutate func(*domain.WorkflowReviewStartRequest)
		want   error
	}{
		{func(r *domain.WorkflowReviewStartRequest) { r.BaseCommit = strings.Repeat("b", 40) }, domain.Stale},
		{func(r *domain.WorkflowReviewStartRequest) { r.Claim.Digest = strings.Repeat("b", 64) }, domain.Stale},
		{func(r *domain.WorkflowReviewStartRequest) { r.Claim.DeliveryID = upstream.DeliveryID }, domain.Stale},
		{func(r *domain.WorkflowReviewStartRequest) { r.Claim.DeliveryDigest = strings.Repeat("c", 64) }, domain.Stale},
		{func(r *domain.WorkflowReviewStartRequest) { r.Claim.RunID = execution.RunID }, domain.Missing},
		{func(r *domain.WorkflowReviewStartRequest) { r.Claim.Attempt++ }, domain.Missing},
		{func(r *domain.WorkflowReviewStartRequest) { r.Claim.Harness = "unverified" }, domain.Denied},
	}
	for _, tc := range invalidAssignments {
		changed := startRequest
		tc.mutate(&changed)
		expectStart(reviewDevice, changed, tc.want)
	}
	startPath := pathPrefix + fmt.Sprint(request.Attempt) + "/review-start"
	startBody, err := json.Marshal(startRequest)
	if err != nil {
		t.Fatal(err)
	}
	expectHTTP(startPath, startBody, http.StatusForbidden, "Bearer "+f.owner)
	expectHTTP(pathPrefix+"%32/review-start", startBody, http.StatusBadRequest, authorization)
	expectHTTP(startPath, body, http.StatusBadRequest, authorization)
	duplicateBase := string(startBody[:len(startBody)-1]) + `,"base_commit":"` + base + `"}`
	expectHTTP(startPath, []byte(duplicateBase), http.StatusBadRequest, authorization)
	if err := pool.QueryRow(ctx, `SELECT status='claimed' AND last_heartbeat_at IS NULL FROM bean_v2_runs WHERE run_id=$1`, request.RunID).
		Scan(&untouched); err != nil || !untouched {
		t.Fatalf("refused starts changed the claim: %v (%v)", untouched, err)
	}

	var before time.Time
	if err := pool.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	started, err := reviewDevice.StartWorkflowReview(ctx, projectID, startRequest)
	if err != nil || started.IssueID != claimed.IssueID || started.RunID != claimed.RunID || started.Attempt != claimed.Attempt ||
		started.Status != "running" || started.BaseCommit != base || started.TargetDeliveryID != claimed.TargetDeliveryID ||
		started.TargetDeliveryDigest != claimed.TargetDeliveryDigest || started.TargetRunID != claimed.TargetRunID ||
		started.TargetAttempt != claimed.TargetAttempt || !reflect.DeepEqual(started.WritePaths, []string{}) ||
		!reflect.DeepEqual(started.UpstreamDeliveries, wantPins) {
		t.Fatalf("real HTTP review start returned %+v (%v)", started, err)
	}
	var heartbeat, replayHeartbeat time.Time
	if err := pool.QueryRow(ctx, `SELECT r.last_heartbeat_at FROM bean_v2_runs r JOIN bean_v2_issues i USING(issue_id)
		WHERE r.run_id=$1 AND r.status='running' AND i.status='in_review' AND i.current_delivery_id=$2`,
		started.RunID, started.TargetDeliveryID).Scan(&heartbeat); err != nil || heartbeat.Before(before) {
		t.Fatalf("start failed to record an initial heartbeat and preserve the Issue state: %v (%v)", heartbeat, err)
	}
	if replay, err := reviewDevice.StartWorkflowReview(ctx, projectID, startRequest); err != nil || !reflect.DeepEqual(replay, started) {
		t.Fatalf("review start replay returned %+v (%v)", replay, err)
	}
	if err := pool.QueryRow(ctx, `SELECT last_heartbeat_at FROM bean_v2_runs WHERE run_id=$1`, started.RunID).
		Scan(&replayHeartbeat); err != nil || !replayHeartbeat.Equal(heartbeat) {
		t.Fatalf("review start replay changed the heartbeat: %v -> %v (%v)", heartbeat, replayHeartbeat, err)
	}
	heartbeatPath := pathPrefix + fmt.Sprint(request.Attempt) + "/review-heartbeat"
	for _, bearer := range []string{f.owner, f.main, legacyWorker} {
		expectHTTP(heartbeatPath, startBody, http.StatusForbidden, "Bearer "+bearer)
	}
	expectHTTP(heartbeatPath, startBody, http.StatusUnauthorized)
	expectHTTP(heartbeatPath, startBody, http.StatusUnauthorized, authorization, authorization)
	expectHTTP(pathPrefix+"%32/review-heartbeat", startBody, http.StatusBadRequest, authorization)
	expectHTTP(heartbeatPath, body, http.StatusBadRequest, authorization)
	expectHTTP(heartbeatPath, []byte(duplicateBase), http.StatusBadRequest, authorization)
	forged := string(startBody[:len(startBody)-1]) + `,"last_heartbeat_at":"2030-01-01T00:00:00Z"}`
	expectHTTP(heartbeatPath, []byte(forged), http.StatusBadRequest, authorization)
	expectHeartbeat(device(origin, reviewer), startRequest, domain.Denied)
	expectHeartbeat(device(server.URL, other), startRequest, domain.Denied)
	expectHeartbeat(executionDevice, startRequest, domain.InvalidDeviceTicket)
	expectHeartbeat(repairedExecutor, startRequest, domain.Denied)
	for _, tc := range invalidAssignments {
		changed := startRequest
		tc.mutate(&changed)
		expectHeartbeat(reviewDevice, changed, tc.want)
	}
	if _, err := reviewDevice.HeartbeatWorkflowExecute(ctx, projectID, domain.WorkflowStartRequest{
		RunID: request.RunID, Attempt: request.Attempt, Revision: request.Revision, Digest: request.Digest, Harness: harness, BaseCommit: base,
	}); !errors.Is(err, domain.Missing) {
		t.Fatalf("execute heartbeat on review Run: %v", err)
	}
	var persisted time.Time
	if err := pool.QueryRow(ctx, `SELECT last_heartbeat_at FROM bean_v2_runs WHERE run_id=$1`, started.RunID).
		Scan(&persisted); err != nil || !persisted.Equal(heartbeat) {
		t.Fatalf("refused HTTP heartbeats changed the review: %v -> %v (%v)", heartbeat, persisted, err)
	}
	beat, err := reviewDevice.HeartbeatWorkflowReview(ctx, projectID, startRequest)
	if err != nil || !reflect.DeepEqual(beat.WorkflowReviewStartReceipt, started) || !beat.LastHeartbeatAt.After(heartbeat) ||
		beat.LastHeartbeatAt.Location() != time.UTC {
		t.Fatalf("HTTP review heartbeat returned %+v (%v), initial %v", beat, err, heartbeat)
	}
	if replay, err := reviewDevice.StartWorkflowReview(ctx, projectID, startRequest); err != nil || !reflect.DeepEqual(replay, started) {
		t.Fatalf("review start replay after heartbeat returned %+v (%v)", replay, err)
	}
	if err := pool.QueryRow(ctx, `SELECT r.last_heartbeat_at FROM bean_v2_runs r JOIN bean_v2_issues i USING(issue_id)
		WHERE r.run_id=$1 AND r.status='running' AND i.status='in_review' AND i.current_delivery_id=$2`,
		started.RunID, started.TargetDeliveryID).Scan(&persisted); err != nil || !persisted.Equal(beat.LastHeartbeatAt) {
		t.Fatalf("review heartbeat persisted %v (%v), want %v", persisted, err, beat.LastHeartbeatAt)
	}
	decision, err := reviewDevice.CompleteWorkflowReview(ctx, domain.WorkflowReviewCompletion{
		ProjectID: projectID, PlanRevision: started.PlanRevision, PlanDigest: started.PlanDigest, IssueID: started.IssueID,
		RunID: started.RunID, Attempt: started.Attempt, DeliveryID: started.TargetDeliveryID, DeliveryDigest: started.TargetDeliveryDigest,
		CompletionKey: "started-review-finish", Verdict: "approved", Reason: "Reviewed the exact downstream candidate.",
	})
	if err != nil || decision.Archived || decision.DeliveryID != started.TargetDeliveryID || decision.DeliveryDigest != started.TargetDeliveryDigest {
		t.Fatalf("started review did not complete its target: %+v (%v)", decision, err)
	}
	expectStart(reviewDevice, startRequest, domain.WrongState)
	expectHeartbeat(reviewDevice, startRequest, domain.WrongState)
	if _, err := owner.AcceptWorkflowDelivery(ctx, projectID, started.TargetDeliveryID, started.TargetDeliveryDigest); err != nil {
		t.Fatal(err)
	}
	approve()
	expect(reviewDevice, request, domain.Stale)
	expectStart(reviewDevice, startRequest, domain.Stale)
	expectHeartbeat(reviewDevice, startRequest, domain.Stale)
	if err := owner.RevokeDevice(ctx, reviewer.Device, reviewer.Generation); err != nil {
		t.Fatal(err)
	}
	expect(reviewDevice, request, domain.InvalidDeviceTicket)
	expectStart(reviewDevice, startRequest, domain.InvalidDeviceTicket)
	expectHeartbeat(reviewDevice, startRequest, domain.InvalidDeviceTicket)
}
