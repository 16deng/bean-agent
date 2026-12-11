package main

import (
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

func TestRD02WorkflowRunHTTP(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	const projectID = "proj_dispatch_fixture"
	baseCommit := strings.Repeat("a", 40)
	owner := client.Client{Addr: f.addr, Token: f.owner}
	main := client.Client{Addr: f.addr, Token: f.main}
	if _, err := owner.RegisterProject(ctx, domain.ProjectRegistration{ProjectID: projectID, Name: "dispatch fixture", InitialCommit: baseCommit}); err != nil {
		t.Fatal(err)
	}
	draft, err := main.DraftWorkflowPlan(ctx, projectID, domain.WorkflowPlanSpec{
		Goal: "Dispatch the first approved Issue", BaseCommit: baseCommit, Acceptor: "owner",
		Issues: []domain.WorkflowIssueSpec{
			{IssueKey: "prepare", Title: "Prepare", Role: "developer", WritePaths: []string{"docs/input.md"}},
			{IssueKey: "consume", Title: "Consume", Role: "developer", DependsOn: []string{"prepare"}, WritePaths: []string{"docs/result.md"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	origin := "http://" + f.addr
	envelope, err := owner.PairDevice(ctx, "dispatch-fixture-worker", 300)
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
	httpClient := &http.Client{Transport: &http.Transport{}}
	t.Cleanup(httpClient.CloseIdleConnections)
	call := func(auth, issueKey, key, digest string, status int) {
		t.Helper()
		path := origin + "/v2/projects/" + projectID + "/plans/1/issues/" + issueKey + "/run-requests/" + key
		req, err := http.NewRequestWithContext(ctx, http.MethodPut, path, strings.NewReader(`{"digest":"`+digest+`"}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", auth)
		req.Header.Set("Content-Type", "application/json")
		response, err := httpClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		result, err := io.ReadAll(response.Body)
		if err != nil || response.StatusCode != status {
			t.Fatalf("PUT %s: got %d, want %d (%s, %v)", issueKey, response.StatusCode, status, result, err)
		}
		var fault struct {
			Error string `json:"error"`
		}
		if err := json.Unmarshal(result, &fault); err != nil || fault.Error == "" {
			t.Fatalf("expected a dispatch error response: %s (%v)", result, err)
		}
	}
	call("Bearer "+f.main, "prepare", "initial", draft.Digest, http.StatusConflict)
	approved, err := owner.ApproveWorkflowPlan(ctx, projectID, draft.Revision, draft.Digest)
	if err != nil {
		t.Fatal(err)
	}
	call("Device "+worker.Ticket, "prepare", "initial", approved.Digest, http.StatusForbidden)
	call("Bearer "+f.main, "consume", "initial", approved.Digest, http.StatusConflict)
	request := domain.WorkflowRunRequest{Revision: approved.Revision, Digest: approved.Digest, IssueKey: "prepare", IdempotencyKey: "initial"}
	first, err := main.DelegateWorkflowRun(ctx, projectID, request)
	if err != nil || first.Attempt != 1 || first.Kind != "execute" || first.PlanDigest != approved.Digest || first.UpstreamDeliveries == nil || len(first.UpstreamDeliveries) != 0 {
		t.Fatalf("unexpected dispatch receipt: %+v (%v)", first, err)
	}
	replay, err := owner.DelegateWorkflowRun(ctx, projectID, request)
	if err != nil || !reflect.DeepEqual(first, replay) {
		t.Fatalf("dispatch replay did not return the original receipt: %+v (%v)", replay, err)
	}
	call("Bearer "+f.main, "prepare", "initial", strings.Repeat("0", 64), http.StatusConflict)
	call("Bearer "+f.main, "prepare", "different", approved.Digest, http.StatusConflict)
	conn, err := pgx.Connect(ctx, f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var count int
	var runStatus, issueStatus string
	if err := conn.QueryRow(ctx, `SELECT count(*), min(r.status), min(i.status)
		FROM bean_v2_runs r JOIN bean_v2_issues i USING (issue_id) WHERE i.project_id=$1`, projectID).Scan(&count, &runStatus, &issueStatus); err != nil ||
		count != 1 || runStatus != "queued" || issueStatus != "ready" {
		t.Fatalf("dispatch should queue one run while the issue awaits a worker: %d %s %s (%v)", count, runStatus, issueStatus, err)
	}
}
