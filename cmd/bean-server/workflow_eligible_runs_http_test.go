package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/control"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/store/postgres"
	"github.com/16deng/bean-agent/internal/workerengine"
)

func workerSelectorState(t *testing.T, session domain.DeviceSession) string {
	t.Helper()
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("private worker sessions require Linux or macOS")
	}
	state := filepath.Join(t.TempDir(), "worker")
	raw, err := json.Marshal(session)
	if err != nil || os.Mkdir(state, 0700) != nil || os.WriteFile(filepath.Join(state, workerengine.SessionFile), raw, 0600) != nil {
		t.Fatal("could not seed private worker state")
	}
	return state
}

func TestWorkerEligibleRunsRejectsUnsafeInputAndReplies(t *testing.T) {
	session := domain.DeviceSession{Device: "fixture", Thread: domain.Thread,
		Ticket: domain.Hash([]byte("synthetic ticket")), Generation: domain.Hash([]byte("synthetic generation"))}
	state := workerSelectorState(t, session)
	trap := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("worker followed a redirect or sent an invalid request")
	}))
	defer trap.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var scope domain.WorkflowEligibleRunsRequest
		if json.NewDecoder(r.Body).Decode(&scope) != nil || r.Header.Get("Authorization") != "Device "+session.Ticket {
			t.Error("invalid discovery request")
			return
		}
		switch scope.Role {
		case "redirect":
			http.Redirect(w, r, trap.URL, http.StatusSeeOther)
		case "fault":
			http.Error(w, session.Ticket, http.StatusForbidden)
		default:
			echo := session.Ticket
			if scope.Role == "digest" {
				echo = domain.Hash([]byte(echo))
			} else if scope.Role == "generation" {
				echo = session.Generation
			}
			_ = json.NewEncoder(w).Encode([]domain.WorkflowEligibleRun{{
				ProjectID: "project", PlanRevision: 1, PlanDigest: domain.Hash([]byte("plan")),
				IssueID: "issue_" + domain.Hash([]byte("issue")), IssueKey: "issue", RunID: "run_" + echo, Attempt: 1, Kind: "execute",
			}})
		}
	}))
	defer server.Close()
	args := []string{"--url", trap.URL, "--state", state, "--project", "project", "--harness", "fixture", "--role", "developer", "--kind", "execute"}
	reject := func(args []string) {
		t.Helper()
		var out bytes.Buffer
		err := listWorkerEligibleRuns(t.Context(), args, &out)
		if err == nil || out.Len() != 0 || strings.Contains(err.Error(), session.Ticket) ||
			strings.Contains(err.Error(), session.Generation) || strings.Contains(err.Error(), domain.Hash([]byte(session.Ticket))) {
			t.Fatal("worker accepted unsafe input or disclosed private data")
		}
	}
	reject(args[2:])
	for index, value := range map[int]string{1: trap.URL + "/path", 3: t.TempDir(), 5: "../other", 7: "", 9: "", 11: "claim"} {
		bad := append([]string(nil), args...)
		bad[index] = value
		reject(bad)
	}
	args[1] = server.URL
	for _, role := range []string{"redirect", "fault", "ticket", "digest", "generation"} {
		args[9] = role
		reject(args)
	}
}

func TestRD02WorkflowEligibleRunsHTTP(t *testing.T) {
	ctx := t.Context()
	store, err := postgres.Open(ctx, database(t))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	const project, otherProject, harness = "discovery-fixture", "discovery-other", "fixture-harness"
	ownerToken, mainToken, workerToken := strings.Repeat("o", 40), strings.Repeat("m", 40), strings.Repeat("w", 40)
	// This fixture policy represents a verified Harness. No Harness process is launched.
	admit := func(scope domain.WorkflowClaimScope) bool {
		return scope.ProjectID == project && scope.Harness == harness &&
			((scope.Role == "developer" && scope.Kind == "execute") || (scope.Role == "reviewer" && scope.Kind == "review"))
	}
	handler, err := control.NewWithWorkflowAdmission(store, ownerToken, mainToken, workerToken, nil, nil, admit)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	defer server.Close()
	dark, err := control.New(store, ownerToken, mainToken, workerToken, nil)
	if err != nil {
		t.Fatal(err)
	}
	withoutAdmission := httptest.NewServer(dark)
	defer withoutAdmission.Close()
	owner := client.Client{Addr: strings.TrimPrefix(server.URL, "http://"), Token: ownerToken}
	base := strings.Repeat("a", 40)
	approve := func(projectID string) domain.WorkflowPlan {
		t.Helper()
		if _, err := owner.RegisterProject(ctx, domain.ProjectRegistration{ProjectID: projectID, Name: projectID, InitialCommit: base}); err != nil {
			t.Fatal(err)
		}
		plan, err := owner.DraftWorkflowPlan(ctx, projectID, domain.WorkflowPlanSpec{
			Goal: "Discovery fixture", BaseCommit: base, Acceptor: "owner", Reviewer: "reviewer",
			Issues: []domain.WorkflowIssueSpec{
				{IssueKey: "documentation", Title: "Documentation", Role: "writer", WritePaths: []string{"doc-private.txt"}},
				{IssueKey: "guide", Title: "Guide", Role: "developer", WritePaths: []string{"guide-private.txt"}},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := owner.ApproveWorkflowPlan(ctx, projectID, plan.Revision, plan.Digest); err != nil {
			t.Fatal(err)
		}
		return plan
	}
	queue := func(plan domain.WorkflowPlan, issue string) domain.WorkflowRunReceipt {
		t.Helper()
		run, err := owner.DelegateWorkflowRun(ctx, plan.ProjectID, domain.WorkflowRunRequest{
			Revision: plan.Revision, Digest: plan.Digest, IssueKey: issue, IdempotencyKey: "queue-fixture",
		})
		if err != nil {
			t.Fatal(err)
		}
		return run
	}
	foreign := queue(approve(otherProject), "guide")
	plan := approve(project)
	otherRole := queue(plan, "documentation")
	execute := queue(plan, "guide")
	pairing, err := client.NewPairing(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	pair := func(name string) (domain.DeviceSession, client.DeviceClient) {
		t.Helper()
		envelope, err := owner.PairDevice(ctx, name, 300)
		if err != nil {
			t.Fatal(err)
		}
		session, err := pairing.Redeem(ctx, envelope)
		if err != nil {
			t.Fatal(err)
		}
		device, err := client.NewDeviceClient(server.URL, session.Ticket)
		if err != nil {
			t.Fatal(err)
		}
		return session, device
	}
	executorSession, executor := pair("fixture-executor")
	reviewerSession, reviewer := pair("fixture-reviewer")
	checkCLI := func(name, origin string, session domain.DeviceSession, scope domain.WorkflowEligibleRunsRequest, wantErr error, want ...domain.WorkflowEligibleRun) {
		t.Run("worker/"+name, func(t *testing.T) {
			state := workerSelectorState(t, session)
			// A worker must use only the supplied loopback URL and paired Device identity.
			out, stderr, err := runBeanCLI(t, &fixture{addr: "unused.invalid:80"}, state, "", "worker", "eligible-runs",
				"--url", origin, "--state", state, "--project", project, "--harness", scope.Harness, "--role", scope.Role, "--kind", scope.Kind)
			if wantErr != nil {
				if err == nil || stderr != wantErr.Error() || out != "" {
					t.Fatal("worker did not return just the expected failure")
				}
				return
			}
			expected, _ := json.Marshal(append([]domain.WorkflowEligibleRun{}, want...))
			if err != nil || stderr != "" || out != string(expected) {
				t.Fatal("worker did not return exactly the eligible selectors")
			}
		})
	}
	request := domain.WorkflowEligibleRunsRequest{Harness: harness, Role: "developer", Kind: "execute", Limit: 1}
	path := "/v2/projects/" + project + "/eligible-runs"
	raw, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	send := func(origin, path, authorization, body string, want int) []byte {
		t.Helper()
		r, err := http.NewRequestWithContext(ctx, http.MethodPost, origin+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if authorization != "" {
			r.Header.Set("Authorization", authorization)
		}
		res, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var reply json.RawMessage
		if err := json.NewDecoder(res.Body).Decode(&reply); err != nil || res.StatusCode != want ||
			res.Header.Get("Cache-Control") != "no-store" || res.Header.Get("Content-Type") != "application/json" {
			t.Fatalf("discovery HTTP %d, cache %q, decode %v, want %d JSON no-store",
				res.StatusCode, res.Header.Get("Cache-Control"), err, want)
		}
		return reply
	}
	reject := func(origin, path, authorization, body string, status int, fault domain.Fault) {
		t.Helper()
		reply := send(origin, path, authorization, body, status)
		var result map[string]domain.Fault
		if err := json.Unmarshal(reply, &result); err != nil || len(result) != 1 || result["error"] != fault {
			t.Fatalf("discovery HTTP %d returned an unexpected fault or fields", status)
		}
	}
	authorization := "Device " + executorSession.Ticket
	reject(withoutAdmission.URL, path, authorization, string(raw), http.StatusForbidden, domain.Denied)
	reject(server.URL, path, "", string(raw), http.StatusUnauthorized, "unauthenticated")
	reject(server.URL, path, "Device "+strings.Repeat("d", 64), string(raw), http.StatusUnauthorized, domain.InvalidDeviceTicket)
	for _, token := range []string{ownerToken, mainToken, workerToken} {
		reject(server.URL, path, "Bearer "+token, string(raw), http.StatusForbidden, domain.Denied)
	}
	reject(server.URL, "/v2/projects/"+otherProject+"/eligible-runs", authorization, string(raw), http.StatusForbidden, domain.Denied)
	for _, body := range []string{
		string(raw[:len(raw)-1]) + `,"project_id":"discovery-other"}`,
		strings.Replace(string(raw), `"limit":1`, `"limit":1,"limit":1`, 1),
		strings.Replace(string(raw), `,"limit":1`, "", 1),
		strings.Replace(string(raw), `"limit":1`, `"limit":null`, 1),
		strings.Replace(string(raw), `"limit":1`, `"limit":101`, 1),
		string(raw) + " {}",
	} {
		reject(server.URL, path, authorization, body, http.StatusBadRequest, domain.Invalid)
	}
	for _, body := range []string{
		strings.Replace(string(raw), `"role":"developer"`, `"role":"writer"`, 1),
		strings.Replace(string(raw), `"harness":"fixture-harness"`, `"harness":"other-harness"`, 1),
	} {
		reject(server.URL, path, authorization, body, http.StatusForbidden, domain.Denied)
	}

	snapshot := func() []byte {
		t.Helper()
		var value []byte
		err := store.Pool.QueryRow(ctx, `SELECT jsonb_build_object(
			'runs', (SELECT jsonb_agg(to_jsonb(r) ORDER BY run_id) FROM bean_v2_runs r),
			'issues', (SELECT jsonb_agg(to_jsonb(i) ORDER BY issue_id) FROM bean_v2_issues i))`).Scan(&value)
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	before := snapshot()
	runs, err := executor.ListWorkflowEligibleRuns(ctx, project, request)
	want := domain.WorkflowEligibleRun{
		ProjectID: project, PlanRevision: plan.Revision, PlanDigest: plan.Digest,
		IssueID: execute.IssueID, IssueKey: execute.IssueKey, RunID: execute.RunID, Attempt: execute.Attempt, Kind: "execute",
	}
	if err != nil || !reflect.DeepEqual(runs, []domain.WorkflowEligibleRun{want}) {
		t.Fatalf("execute selectors: %+v (%v)", runs, err)
	}
	checkCLI("default-denied", withoutAdmission.URL, executorSession, request, domain.Denied)
	checkCLI("execute", server.URL, executorSession, request, nil, want)
	reply := send(server.URL, path, authorization, string(raw), http.StatusOK)
	for _, private := range []string{base, "guide-private.txt", "doc-private.txt", executorSession.Ticket, executorSession.Generation, foreign.RunID, otherRole.RunID} {
		if bytes.Contains(reply, []byte(private)) {
			t.Fatal("selector response exposed inputs, credentials or a different queue")
		}
	}
	if !bytes.Equal(before, snapshot()) {
		t.Fatal("execute discovery mutated a Run or Issue")
	}

	// Only the subsequent explicit Claim obtains an assignment.
	claim, err := executor.ClaimWorkflowRun(ctx, project, domain.WorkflowClaimRequest{
		RunID: want.RunID, Revision: want.PlanRevision, Digest: want.PlanDigest, Harness: request.Harness,
	})
	if err != nil || claim.Status != "claimed" || claim.RunID != want.RunID {
		t.Fatalf("claim discovered execute: %+v (%v)", claim, err)
	}
	if runs, err := executor.ListWorkflowEligibleRuns(ctx, project, request); err != nil ||
		!reflect.DeepEqual(runs, []domain.WorkflowEligibleRun{}) {
		t.Fatalf("claimed or other-role Run remained eligible: %+v (%v)", runs, err)
	}
	if _, err := executor.StartWorkflowExecute(ctx, project, domain.WorkflowStartRequest{
		RunID: claim.RunID, Attempt: claim.Attempt, Revision: claim.PlanRevision, Digest: claim.PlanDigest,
		Harness: claim.Harness, BaseCommit: base,
	}); err != nil {
		t.Fatal(err)
	}
	delivery, err := executor.CompleteWorkflowExecute(ctx, domain.WorkflowExecuteCompletion{
		ProjectID: project, PlanRevision: claim.PlanRevision, PlanDigest: claim.PlanDigest, IssueID: claim.IssueID,
		RunID: claim.RunID, Attempt: claim.Attempt, CompletionKey: "fixture-completion",
		WorkflowDeliveryEvidence: domain.WorkflowDeliveryEvidence{
			PatchText: "diff --git a/guide-private.txt b/guide-private.txt\n--- a/guide-private.txt\n+++ b/guide-private.txt\n@@ -1 +1 @@\n-base\n+private patch\n",
			Summary:   "private evidence", Checks: []domain.WorkflowCheckResult{},
		},
		WorkNote: "private work note",
	})
	if err != nil {
		t.Fatal(err)
	}
	review, err := owner.DelegateWorkflowReview(ctx, project, domain.WorkflowReviewRequest{
		WorkflowRunRequest: domain.WorkflowRunRequest{Revision: plan.Revision, Digest: plan.Digest, IssueKey: execute.IssueKey, IdempotencyKey: "fixture-review"},
		DeliveryID:         delivery.DeliveryID, DeliveryDigest: delivery.DeliveryDigest,
	})
	if err != nil {
		t.Fatal(err)
	}
	reviewRequest := domain.WorkflowEligibleRunsRequest{Harness: harness, Role: "reviewer", Kind: "review", Limit: 1}
	reviewWant := want
	reviewWant.Kind, reviewWant.RunID, reviewWant.Attempt = "review", review.RunID, review.Attempt
	reviewWant.TargetDeliveryID, reviewWant.TargetDeliveryDigest = delivery.DeliveryID, delivery.DeliveryDigest
	reviewWant.TargetRunID, reviewWant.TargetAttempt = execute.RunID, execute.Attempt
	before = snapshot()
	runs, err = reviewer.ListWorkflowEligibleRuns(ctx, project, reviewRequest)
	if err != nil || !reflect.DeepEqual(runs, []domain.WorkflowEligibleRun{reviewWant}) {
		t.Fatalf("review selectors: %+v (%v)", runs, err)
	}
	checkCLI("review", server.URL, reviewerSession, reviewRequest, nil, reviewWant)
	checkCLI("own-review-hidden", server.URL, executorSession, reviewRequest, nil)
	if runs, err := executor.ListWorkflowEligibleRuns(ctx, project, reviewRequest); err != nil ||
		!reflect.DeepEqual(runs, []domain.WorkflowEligibleRun{}) {
		t.Fatalf("executor saw its own review selector: %+v (%v)", runs, err)
	}
	reviewBody, err := json.Marshal(reviewRequest)
	if err != nil {
		t.Fatal(err)
	}
	reply = send(server.URL, path, "Device "+reviewerSession.Ticket, string(reviewBody), http.StatusOK)
	for _, private := range []string{"private patch", "private evidence", "private work note", reviewerSession.Ticket, reviewRequest.Harness, "guide-private.txt"} {
		if bytes.Contains(reply, []byte(private)) {
			t.Fatal("review discovery returned material beyond its selector")
		}
	}
	if !bytes.Equal(before, snapshot()) {
		t.Fatal("review discovery mutated a Run or Issue")
	}
	reviewClaim, err := reviewer.ClaimWorkflowReview(ctx, project, domain.WorkflowReviewClaimRequest{
		RunID: reviewWant.RunID, Attempt: reviewWant.Attempt, Revision: reviewWant.PlanRevision, Digest: reviewWant.PlanDigest,
		Harness: harness, DeliveryID: reviewWant.TargetDeliveryID, DeliveryDigest: reviewWant.TargetDeliveryDigest,
	})
	if err != nil || reviewClaim.Status != "claimed" || reviewClaim.TargetRunID != execute.RunID {
		t.Fatalf("claim discovered review: %+v (%v)", reviewClaim, err)
	}
	if err := owner.RevokeDevice(ctx, reviewerSession.Device, reviewerSession.Generation); err != nil {
		t.Fatal(err)
	}
	if runs, err := reviewer.ListWorkflowEligibleRuns(ctx, project, reviewRequest); err != domain.InvalidDeviceTicket || runs != nil {
		t.Fatalf("revoked discovery: %+v (%v)", runs, err)
	}
	checkCLI("revoked", server.URL, reviewerSession, reviewRequest, domain.InvalidDeviceTicket)
}
