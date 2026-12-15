package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestRD02WorkflowLossMonitor(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	owner := client.Client{Addr: f.addr, Token: f.owner}
	const projectID = "loss-monitor-fixture"
	base := strings.Repeat("a", 40)
	if _, err := owner.RegisterProject(ctx, domain.ProjectRegistration{ProjectID: projectID, Name: projectID, InitialCommit: base}); err != nil {
		t.Fatal(err)
	}
	plan, err := owner.DraftWorkflowPlan(ctx, projectID, domain.WorkflowPlanSpec{
		Goal: "Expire lost attempts", BaseCommit: base, Acceptor: "owner",
		Issues: []domain.WorkflowIssueSpec{
			{IssueKey: "startup", Title: "Lost while offline", Role: "developer", WritePaths: []string{"startup.txt"}},
			{IssueKey: "periodic", Title: "Lost while serving", Role: "developer", WritePaths: []string{"periodic.txt"}},
			{IssueKey: "fresh", Title: "Still reporting", Role: "developer", WritePaths: []string{"fresh.txt"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := owner.ApproveWorkflowPlan(ctx, projectID, plan.Revision, plan.Digest); err != nil {
		t.Fatal(err)
	}
	queue := func(key string) domain.WorkflowRunReceipt {
		t.Helper()
		run, err := owner.DelegateWorkflowRun(ctx, projectID, domain.WorkflowRunRequest{
			Revision: plan.Revision, Digest: plan.Digest, IssueKey: key, IdempotencyKey: key,
		})
		if err != nil {
			t.Fatal(err)
		}
		return run
	}
	startup, periodic, fresh := queue("startup"), queue("periodic"), queue("fresh")
	f.stop()
	pool, err := pgxpool.New(ctx, f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	// Simulate running slots and a heartbeat that expired while the server was down.
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `UPDATE bean_v2_runs SET status='running', worker_device='fixture:'||repeat('a',64),
		harness='fixture', last_heartbeat_at=CASE WHEN run_id=$1 THEN statement_timestamp()-interval '3 minutes'
		ELSE statement_timestamp()-interval '1 minute' END WHERE run_id IN ($1,$2,$3)`, startup.RunID, periodic.RunID, fresh.RunID); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `UPDATE bean_v2_issues SET status='running' WHERE issue_id IN ($1,$2,$3)`, startup.IssueID, periodic.IssueID, fresh.IssueID); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	states := func(ctx context.Context, run domain.WorkflowRunReceipt) (string, string, error) {
		var runState, issueState string
		err := pool.QueryRow(ctx, `SELECT r.status,i.status FROM bean_v2_runs r JOIN bean_v2_issues i USING(issue_id)
			WHERE r.run_id=$1`, run.RunID).Scan(&runState, &issueState)
		return runState, issueState, err
	}
	waitForLoss := func(run domain.WorkflowRunReceipt, timeout time.Duration) {
		t.Helper()
		wait, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		poll := time.NewTicker(50 * time.Millisecond)
		defer poll.Stop()
		for {
			runState, issueState, err := states(wait, run)
			if err != nil {
				t.Fatal(err)
			}
			if runState == "needs_check" && issueState == "needs_check" {
				return
			}
			if runState != "running" || issueState != "running" {
				t.Fatalf("Run %s observed inconsistent lifecycle %s/%s", run.RunID, runState, issueState)
			}
			select {
			case <-wait.Done():
				t.Fatalf("Run %s did not enter needs_check within %v", run.RunID, timeout)
			case <-poll.C:
			}
		}
	}
	f.start()
	waitForLoss(startup, 5*time.Second)
	if _, err := pool.Exec(ctx, `UPDATE bean_v2_runs SET last_heartbeat_at=statement_timestamp()-interval '3 minutes' WHERE run_id=$1`, periodic.RunID); err != nil {
		t.Fatal(err)
	}
	waitForLoss(periodic, workflowLossScanInterval+5*time.Second)
	if run, issue, err := states(ctx, fresh); err != nil || run != "running" || issue != "running" {
		t.Fatalf("fresh slot: %s/%s (%v)", run, issue, err)
	}
	var runs int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM bean_v2_runs`).Scan(&runs); err != nil || runs != 3 {
		t.Fatalf("monitor changed attempt count to %d (%v)", runs, err)
	}
}
