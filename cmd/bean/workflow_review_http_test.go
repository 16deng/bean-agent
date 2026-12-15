package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

func TestRD02WorkflowReviewReworkTargetHTTP(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	owner := client.Client{Addr: f.addr, Token: f.owner}
	main := client.Client{Addr: f.addr, Token: f.main}
	const project = "dispatch-target"
	base := strings.Repeat("a", 40)
	if _, err := owner.RegisterProject(ctx, domain.ProjectRegistration{ProjectID: project, Name: project, InitialCommit: base}); err != nil {
		t.Fatal(err)
	}
	draft, err := main.DraftWorkflowPlan(ctx, project, domain.WorkflowPlanSpec{
		Goal: "Check dispatch targets", BaseCommit: base, Acceptor: "owner", Reviewer: "reviewer",
		Issues: []domain.WorkflowIssueSpec{{IssueKey: "prepare", Title: "Prepare", Role: "developer"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Send both requests through the server, bypassing client-side validation.
	checkBoth := func(projectID, revision, issue string, body any, want domain.Fault) {
		t.Helper()
		for _, action := range []string{"review", "rework"} {
			path := fmt.Sprintf("/v2/projects/%s/plans/%s/issues/%s/%s-requests/probe", projectID, revision, issue, action)
			if _, err := main.Call(ctx, http.MethodPut, path, body); !errors.Is(err, want) {
				t.Fatalf("PUT %s: got %v, want %v", path, err, want)
			}
		}
	}
	target := domain.WorkflowDeliverySelection{PlanDigest: draft.Digest, DeliveryID: "absent", DeliveryDigest: strings.Repeat("b", 64)}
	checkBoth(project, "1", "prepare", target, domain.Stale)
	if _, err := owner.ApproveWorkflowPlan(ctx, project, draft.Revision, draft.Digest); err != nil {
		t.Fatal(err)
	}
	invalid := target
	invalid.DeliveryID = "bad/id"
	duplicate := json.RawMessage(fmt.Sprintf(`{"digest":%q,"delivery_id":"a","delivery_id":"b","delivery_digest":%q}`, draft.Digest, target.DeliveryDigest))
	checkBoth("absent", "1", "prepare", invalid, domain.Invalid)
	checkBoth("absent", "1", "prepare", duplicate, domain.Invalid)
	checkBoth("absent", "1", "prepare", target, domain.Missing)
	checkBoth(project, "bad", "prepare", target, domain.Invalid)
	checkBoth(project, "2", "absent", target, domain.Stale)
	checkBoth(project, "1", "absent", target, domain.Missing)
	checkBoth(project, "1", "prepare", target, domain.Stale)
	stale := target
	stale.PlanDigest = strings.Repeat("c", 64)
	checkBoth(project, "1", "absent", stale, domain.Stale)

	// An existing key must take precedence even when the plan digest is stale.
	run, err := main.DelegateWorkflowRun(ctx, project, domain.WorkflowRunRequest{
		Revision: draft.Revision, Digest: draft.Digest, IssueKey: "prepare", IdempotencyKey: "probe",
	})
	if err != nil {
		t.Fatal(err)
	}
	checkBoth(project, "1", "prepare", stale, domain.KeyConflict)

	conn, err := pgx.Connect(ctx, f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var unchanged bool
	if err := conn.QueryRow(ctx, `SELECT count(*)=1 AND bool_and(r.run_id=$1 AND r.status='queued'
		AND i.status='ready' AND i.current_delivery_id IS NULL) FROM bean_v2_runs r JOIN bean_v2_issues i USING (issue_id)`,
		run.RunID).Scan(&unchanged); err != nil || !unchanged {
		t.Fatalf("rejected dispatch changed the issue or original queue: %v", err)
	}
}

func TestRD02WorkflowReviewHTTP(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	owner := client.Client{Addr: f.addr, Token: f.owner}
	main := client.Client{Addr: f.addr, Token: f.main}
	origin := "http://" + f.addr
	const projectID = "review-dispatch-fixture"
	base := strings.Repeat("a", 40)
	if _, err := owner.RegisterProject(ctx, domain.ProjectRegistration{ProjectID: projectID, Name: projectID, InitialCommit: base}); err != nil {
		t.Fatal(err)
	}
	spec := domain.WorkflowPlanSpec{
		Goal: "Queue an exact delivery for review", BaseCommit: base, Acceptor: "owner", Reviewer: "reviewer",
		Issues: []domain.WorkflowIssueSpec{{IssueKey: "prepare", Title: "Prepare", Role: "developer"}},
	}
	draft, err := main.DraftWorkflowPlan(ctx, projectID, spec)
	if err != nil {
		t.Fatal(err)
	}
	request := domain.WorkflowReviewRequest{
		WorkflowRunRequest: domain.WorkflowRunRequest{Revision: draft.Revision, Digest: draft.Digest, IssueKey: "prepare", IdempotencyKey: "first-review"},
		DeliveryID:         "unavailable", DeliveryDigest: strings.Repeat("b", 64),
	}
	expect := func(r domain.WorkflowReviewRequest, want error) {
		t.Helper()
		if _, err := main.DelegateWorkflowReview(ctx, projectID, r); !errors.Is(err, want) {
			t.Fatalf("review dispatch %s: got %v, want %v", r.IdempotencyKey, err, want)
		}
	}
	expect(request, domain.Stale)
	if _, err := owner.ApproveWorkflowPlan(ctx, projectID, draft.Revision, draft.Digest); err != nil {
		t.Fatal(err)
	}
	expect(request, domain.Stale)
	executeRequest := request.WorkflowRunRequest
	executeRequest.IdempotencyKey = "first-execute"
	execution, err := main.DelegateWorkflowRun(ctx, projectID, executeRequest)
	if err != nil {
		t.Fatal(err)
	}
	envelope, err := owner.PairDevice(ctx, "review-dispatch-executor", 300)
	if err != nil {
		t.Fatal(err)
	}
	pairing, err := client.NewPairing(origin)
	if err != nil {
		t.Fatal(err)
	}
	worker, err := pairing.Redeem(ctx, envelope)
	if err != nil {
		t.Fatal(err)
	}
	device, err := client.NewDeviceClient(origin, worker.Ticket)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(ctx, f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	pins := []domain.WorkflowUpstreamDelivery{{IssueKey: "input", DeliveryID: "accepted-input", Digest: strings.Repeat("c", 64)}}
	// The Worker claim and frozen upstream inputs are supplied by the fixture;
	// execute completion and review dispatch use the real control routes.
	lifecycle := worker.Device + ":" + worker.Generation
	exec(`UPDATE bean_v2_runs SET status='running',worker_device=$2,harness='fixture',upstream_deliveries_json=$3 WHERE run_id=$1`,
		execution.RunID, lifecycle, pins)
	complete := func(run string, attempt int, summary string) domain.WorkflowCompletionReceipt {
		t.Helper()
		exec(`UPDATE bean_v2_issues SET status='running' WHERE issue_id=$1`, execution.IssueID)
		result, err := device.CompleteWorkflowExecute(ctx, domain.WorkflowExecuteCompletion{
			ProjectID: projectID, PlanRevision: draft.Revision, PlanDigest: draft.Digest,
			IssueID: execution.IssueID, RunID: run, Attempt: attempt, CompletionKey: "completion",
			WorkflowDeliveryEvidence: domain.WorkflowDeliveryEvidence{Summary: summary, Checks: []domain.WorkflowCheckResult{}},
		})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	first := complete(execution.RunID, execution.Attempt, "First candidate")
	request.DeliveryID, request.DeliveryDigest = first.DeliveryID, first.DeliveryDigest
	path := "/v2/projects/" + projectID + "/plans/1/issues/prepare/review-requests/first-review"
	body, err := json.Marshal(map[string]string{"digest": request.Digest, "delivery_id": request.DeliveryID, "delivery_digest": request.DeliveryDigest})
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, origin+path, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Device "+worker.Ticket)
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusForbidden {
		t.Fatalf("Device dispatch got HTTP %d", res.StatusCode)
	}
	for _, field := range []string{
		`"digest":"` + request.Digest + `"`,
		`"delivery_id":"` + request.DeliveryID + `"`,
		`"delivery_digest":"` + request.DeliveryDigest + `"`,
		`"Delivery_ID":"` + request.DeliveryID + `"`,
	} {
		ambiguous := string(body[:len(body)-1]) + "," + field + "}"
		if _, err := owner.Call(ctx, http.MethodPut, path, json.RawMessage(ambiguous)); !errors.Is(err, domain.Invalid) {
			t.Fatalf("review with repeated or unknown field: got %v, want %v", err, domain.Invalid)
		}
	}
	invalid := request
	invalid.DeliveryDigest = strings.Repeat("d", 64)
	expect(invalid, domain.Stale)
	wrongIssue := request
	wrongIssue.IssueKey = "unrelated"
	expect(wrongIssue, domain.Missing)
	collision := request
	collision.IdempotencyKey = executeRequest.IdempotencyKey
	expect(collision, domain.KeyConflict)

	var receipts [4]domain.WorkflowReviewReceipt
	var failures [4]error
	var group sync.WaitGroup
	for i, caller := range []client.Client{owner, main, owner, main} {
		group.Go(func() { receipts[i], failures[i] = caller.DelegateWorkflowReview(ctx, projectID, request) })
	}
	group.Wait()
	for i, receipt := range receipts {
		if failures[i] != nil || !reflect.DeepEqual(receipt, receipts[0]) || receipt.Kind != "review" || receipt.Attempt != 2 ||
			receipt.IssueID != execution.IssueID || receipt.TargetDeliveryID != first.DeliveryID ||
			receipt.TargetDeliveryDigest != first.DeliveryDigest || !reflect.DeepEqual(receipt.UpstreamDeliveries, pins) {
			t.Fatalf("unexpected or unequal review receipt %d: %+v (%v)", i, receipt, failures[i])
		}
	}
	expect(invalid, domain.KeyConflict)
	duplicate := request
	duplicate.IdempotencyKey = "second-key-same-candidate"
	expect(duplicate, domain.WrongState)
	if _, err := owner.AcceptWorkflowDelivery(ctx, projectID, first.DeliveryID, first.DeliveryDigest); !errors.Is(err, domain.WrongState) {
		t.Fatalf("queueing a review must not permit sign-off: %v", err)
	}
	reworkRequest := domain.WorkflowReworkRequest{
		WorkflowRunRequest: domain.WorkflowRunRequest{
			Revision: draft.Revision, Digest: draft.Digest, IssueKey: "prepare", IdempotencyKey: "approve-then-rework",
		},
		DeliveryID: first.DeliveryID, DeliveryDigest: first.DeliveryDigest,
	}
	if _, err := main.DelegateWorkflowRework(ctx, projectID, reworkRequest); !errors.Is(err, domain.WrongState) {
		t.Fatalf("rework attempted before the review decision: %v", err)
	}

	reviewerCode, err := owner.PairDevice(ctx, "independent-http-reviewer", 300)
	if err != nil {
		t.Fatal(err)
	}
	reviewer, err := pairing.Redeem(ctx, reviewerCode)
	if err != nil {
		t.Fatal(err)
	}
	reviewDevice, err := client.NewDeviceClient(origin, reviewer.Ticket)
	if err != nil {
		t.Fatal(err)
	}
	assignReview := func(run domain.WorkflowReviewReceipt) domain.WorkflowReviewCompletion {
		t.Helper()
		exec(`UPDATE bean_v2_runs SET status='running',worker_device=$2,harness='fixture-review' WHERE run_id=$1`,
			run.RunID, reviewer.Device+":"+reviewer.Generation)
		return domain.WorkflowReviewCompletion{
			ProjectID: projectID, PlanRevision: draft.Revision, PlanDigest: draft.Digest, IssueID: run.IssueID,
			RunID: run.RunID, Attempt: run.Attempt, CompletionKey: "decision",
			DeliveryID: run.TargetDeliveryID, DeliveryDigest: run.TargetDeliveryDigest, Verdict: "approved", Reason: "Reviewed the exact candidate.",
		}
	}
	decision := assignReview(receipts[0])
	decisionPath := fmt.Sprintf("/v2/projects/%s/runs/%s/attempts/%d/review-completion-requests/", projectID, decision.RunID, decision.Attempt)
	for _, actor := range []client.Client{owner, main} {
		if _, err := actor.Call(ctx, http.MethodPut, decisionPath+decision.CompletionKey, decision); !errors.Is(err, domain.Denied) {
			t.Fatalf("human credential must be denied review completion: %v", err)
		}
	}
	if _, err := device.CompleteWorkflowReview(ctx, decision); !errors.Is(err, domain.Denied) {
		t.Fatalf("execute Device review: %v", err)
	}
	decisionBody, err := json.Marshal(decision)
	if err != nil {
		t.Fatal(err)
	}
	repeatedVerdict := append(bytes.Clone(decisionBody[:len(decisionBody)-1]), []byte(`,"verdict":"approved"}`)...)
	for _, invalidCase := range []struct {
		key  string
		body []byte
	}{
		{key: "another-key", body: decisionBody},
		{key: decision.CompletionKey, body: repeatedVerdict},
	} {
		req, err := http.NewRequestWithContext(ctx, http.MethodPut, origin+decisionPath+invalidCase.key, bytes.NewReader(invalidCase.body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Device "+reviewer.Ticket)
		req.Header.Set("Content-Type", "application/json")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusBadRequest {
			t.Fatalf("ambiguous review completion got HTTP %d", res.StatusCode)
		}
	}
	var count int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM bean_v2_review_receipts`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("forbidden review completion wrote a receipt: %d (%v)", count, err)
	}
	applied, err := reviewDevice.CompleteWorkflowReview(ctx, decision)
	if err != nil || applied.Archived || applied.Verdict != "approved" || applied.DeliveryDigest != first.DeliveryDigest {
		t.Fatalf("independent review completion: %+v (%v)", applied, err)
	}
	if repeated, err := reviewDevice.CompleteWorkflowReview(ctx, decision); err != nil || repeated != applied {
		t.Fatalf("independent review completion replay: %+v (%v)", repeated, err)
	}
	changedDecision := decision
	changedDecision.Reason = "Changed decision evidence."
	if _, err := reviewDevice.CompleteWorkflowReview(ctx, changedDecision); !errors.Is(err, domain.KeyConflict) {
		t.Fatalf("changed review request: %v", err)
	}
	reviewed, err := owner.WorkflowDelivery(ctx, projectID, first.DeliveryID)
	if err != nil || reviewed.IssueStatus != "awaiting_accept" || reviewed.ReviewVerdict == nil ||
		*reviewed.ReviewVerdict != "approved" || reviewed.AcceptedAt != nil {
		t.Fatalf("review completion changed the exact acceptance gate: %+v (%v)", reviewed, err)
	}

	wrongRework := reworkRequest
	wrongRework.DeliveryDigest = strings.Repeat("e", 64)
	if _, err := main.DelegateWorkflowRework(ctx, projectID, wrongRework); !errors.Is(err, domain.Stale) {
		t.Fatalf("rework with altered delivery: %v", err)
	}
	reworkPath := "/v2/projects/" + projectID + "/plans/1/issues/prepare/rework-requests/" + reworkRequest.IdempotencyKey
	forbiddenRework, err := http.NewRequestWithContext(ctx, http.MethodPut, origin+reworkPath, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	forbiddenRework.Header.Set("Authorization", "Device "+worker.Ticket)
	forbiddenRework.Header.Set("Content-Type", "application/json")
	res, err = http.DefaultClient.Do(forbiddenRework)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusForbidden {
		t.Fatalf("Device rework got HTTP %d", res.StatusCode)
	}
	var reworks [4]domain.WorkflowReworkReceipt
	for i, caller := range []client.Client{owner, main, owner, main} {
		group.Go(func() { reworks[i], failures[i] = caller.DelegateWorkflowRework(ctx, projectID, reworkRequest) })
	}
	group.Wait()
	for i, r := range reworks {
		if failures[i] != nil || !reflect.DeepEqual(r, reworks[0]) || r.Attempt != 3 || r.Kind != "execute" ||
			r.PreviousDeliveryID != first.DeliveryID || r.PreviousDeliveryDigest != first.DeliveryDigest {
			t.Fatalf("rework receipt %d: %+v (%v)", i, r, failures[i])
		}
	}
	if _, err := main.DelegateWorkflowRework(ctx, projectID, wrongRework); !errors.Is(err, domain.KeyConflict) {
		t.Fatalf("rework idempotency conflict: %v", err)
	}
	if _, err := owner.AcceptWorkflowDelivery(ctx, projectID, first.DeliveryID, first.DeliveryDigest); !errors.Is(err, domain.WrongState) {
		t.Fatalf("the queued replacement must block A1 sign-off: %v", err)
	}
	replacement := reworks[0]
	// Only the Worker claim/start state is supplied by the fixture.
	exec(`UPDATE bean_v2_runs SET status='running',worker_device=$2,harness='fixture' WHERE run_id=$1`, replacement.RunID, lifecycle)
	second := complete(replacement.RunID, replacement.Attempt, "Replacement candidate")
	if _, err := owner.AcceptWorkflowDelivery(ctx, projectID, first.DeliveryID, first.DeliveryDigest); !errors.Is(err, domain.Stale) {
		t.Fatalf("old candidate must be stale after replacement: %v", err)
	}
	expect(duplicate, domain.Stale)
	staleRework := reworkRequest
	staleRework.IdempotencyKey = "replace-old-after-new-delivery"
	if _, err := owner.DelegateWorkflowRework(ctx, projectID, staleRework); !errors.Is(err, domain.Stale) {
		t.Fatalf("rework of a replaced candidate: %v", err)
	}
	replay, err := main.DelegateWorkflowReview(ctx, projectID, request)
	if err != nil || !reflect.DeepEqual(replay, receipts[0]) {
		t.Fatalf("old key must still return the original receipt: %+v (%v)", replay, err)
	}
	next := request
	next.IdempotencyKey, next.DeliveryID, next.DeliveryDigest = "replacement-review", second.DeliveryID, second.DeliveryDigest
	review, err := main.DelegateWorkflowReview(ctx, projectID, next)
	if err != nil || review.Attempt != 4 || review.TargetDeliveryID != second.DeliveryID || review.TargetDeliveryDigest != second.DeliveryDigest {
		t.Fatalf("replacement review: %+v (%v)", review, err)
	}
	var retainedState string
	if err := conn.QueryRow(ctx, `SELECT count(*),min(i.status) FROM bean_v2_runs r
		JOIN bean_v2_issues i USING(issue_id) WHERE i.issue_id=$1 AND r.kind='review'`, execution.IssueID).
		Scan(&count, &retainedState); err != nil || count != 2 || retainedState != "in_review" {
		t.Fatalf("two exact review attempts must retain the current review gate: %d, %s (%v)", count, retainedState, err)
	}

	lateDecision := assignReview(review)
	spec.Goal = "New approved revision"
	replacementPlan, err := main.DraftWorkflowPlan(ctx, projectID, spec)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := owner.ApproveWorkflowPlan(ctx, projectID, replacementPlan.Revision, replacementPlan.Digest); err != nil {
		t.Fatal(err)
	}
	newKey := next
	newKey.IdempotencyKey = "superseded-plan-review"
	expect(newKey, domain.Stale)
	if archivedRework, err := owner.DelegateWorkflowRework(ctx, projectID, reworkRequest); err != nil || !reflect.DeepEqual(archivedRework, replacement) {
		t.Fatalf("plan supersession changed the rework receipt: %+v (%v)", archivedRework, err)
	}
	archivedReview, err := owner.DelegateWorkflowReview(ctx, projectID, next)
	if err != nil || !reflect.DeepEqual(archivedReview, review) {
		t.Fatalf("plan supersession changed an existing receipt: %+v (%v)", archivedReview, err)
	}
	late, err := reviewDevice.CompleteWorkflowReview(ctx, lateDecision)
	if err != nil || !late.Archived || late.DeliveryID != second.DeliveryID {
		t.Fatalf("superseded review evidence: %+v (%v)", late, err)
	}
	if repeated, err := reviewDevice.CompleteWorkflowReview(ctx, lateDecision); err != nil || repeated != late {
		t.Fatalf("superseded review completion replay: %+v (%v)", repeated, err)
	}
	lateDelivery, err := owner.WorkflowDelivery(ctx, projectID, second.DeliveryID)
	if err != nil || lateDelivery.ReviewVerdict != nil || lateDelivery.AcceptedAt != nil {
		t.Fatalf("archived review changed the delivery decision: %+v (%v)", lateDelivery, err)
	}
}
