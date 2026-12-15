package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

// TestRD02DispatchReplayBaseline measures the actual local HTTP/PG boundary.
// It is opt-in and never starts a worker or a model.
func TestRD02DispatchReplayBaseline(t *testing.T) {
	if os.Getenv("BEAN_BENCH_RD02_DISPATCH") != "1" {
		t.Skip("use scripts/bench-rd02-dispatch.sh for the isolated PostgreSQL baseline")
	}
	requireDispatchBenchmarkCluster(t)
	f := setup(t)
	ctx := t.Context()
	owner := client.Client{Addr: f.addr, Token: f.owner}
	main := client.Client{Addr: f.addr, Token: f.main}
	const projectID = "proj_dispatch_baseline"
	base := strings.Repeat("a", 40)
	if _, err := owner.RegisterProject(ctx, domain.ProjectRegistration{ProjectID: projectID, Name: "Dispatch baseline (fixture)", InitialCommit: base}); err != nil {
		t.Fatal(err)
	}
	db, err := pgx.Connect(ctx, f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(ctx)
	var serverVersion string
	if err := db.QueryRow(ctx, "SHOW server_version").Scan(&serverVersion); err != nil {
		t.Fatal(err)
	}
	t.Logf("local fixture: %s %s/%s cpu_count=%d gomaxprocs=%d postgres=%s", runtime.Version(), runtime.GOOS, runtime.GOARCH, runtime.NumCPU(), runtime.GOMAXPROCS(0), serverVersion)

	const rounds = 6
	for _, concurrency := range []int{1, 8, 32} {
		t.Run(fmt.Sprintf("clients_%d", concurrency), func(t *testing.T) {
			latencies := make([]time.Duration, 0, concurrency*rounds)
			bursts := make([]time.Duration, 0, rounds)
			for round := 0; round < rounds; round++ {
				plan, err := main.DraftWorkflowPlan(ctx, projectID, domain.WorkflowPlanSpec{
					Goal: "Queue one fixture Issue", BaseCommit: base, Acceptor: "owner",
					Issues: []domain.WorkflowIssueSpec{{IssueKey: "prepare", Title: "Prepare fixture", Role: "developer"}},
				})
				if err != nil {
					t.Fatal(err)
				}
				plan, err = owner.ApproveWorkflowPlan(ctx, projectID, plan.Revision, plan.Digest)
				if err != nil {
					t.Fatal(err)
				}
				request := domain.WorkflowRunRequest{Revision: plan.Revision, Digest: plan.Digest, IssueKey: "prepare", IdempotencyKey: "initial"}
				type result struct {
					receipt domain.WorkflowRunReceipt
					elapsed time.Duration
					err     error
				}
				results := make([]result, concurrency)
				start := make(chan struct{})
				var prepared, done sync.WaitGroup
				prepared.Add(concurrency)
				done.Add(concurrency)
				for i := range results {
					go func(i int) {
						defer done.Done()
						prepared.Done()
						<-start
						began := time.Now()
						r, err := main.DelegateWorkflowRun(ctx, projectID, request)
						results[i] = result{receipt: r, elapsed: time.Since(began), err: err}
					}(i)
				}
				prepared.Wait()
				began := time.Now()
				close(start)
				done.Wait()
				bursts = append(bursts, time.Since(began))
				for i, entry := range results {
					if entry.err != nil || !reflect.DeepEqual(entry.receipt, results[0].receipt) {
						t.Fatalf("round %d caller %d did not get the same receipt: %v", round+1, i+1, entry.err)
					}
					latencies = append(latencies, entry.elapsed)
				}
				var count int
				var runID, status string
				err = db.QueryRow(ctx, `SELECT count(*), COALESCE(min(r.run_id), ''), COALESCE(min(r.status), '')
					FROM bean_v2_runs r JOIN bean_v2_issues i USING (issue_id)
					WHERE i.project_id=$1 AND i.plan_revision=$2 AND i.issue_key=$3`,
					projectID, plan.Revision, request.IssueKey).Scan(&count, &runID, &status)
				if err != nil || count != 1 || runID != results[0].receipt.RunID || status != "queued" {
					t.Fatalf("round %d: wanted exactly one queued Run matching the receipt, got count=%d status=%s (%v)", round+1, count, status, err)
				}
			}
			slices.Sort(latencies)
			slices.Sort(bursts)
			t.Logf("dispatch replay: clients=%d rounds=%d receipts=%d request_p50=%s request_p95=%s request_max=%s burst_max=%s queued_per_round=1",
				concurrency, rounds, len(latencies), dispatchSamplePercentile(latencies, 50),
				dispatchSamplePercentile(latencies, 95), latencies[len(latencies)-1], bursts[len(bursts)-1])
		})
	}
}

// dispatchSamplePercentile selects the nearest rank from sorted, nonempty samples.
func dispatchSamplePercentile(samples []time.Duration, p int) time.Duration {
	return samples[(len(samples)*p+99)/100-1]
}

// Verify the runner's private database before setup can create any schemas.
// A loopback URL alone would also match an unrelated developer database.
func requireDispatchBenchmarkCluster(t *testing.T) {
	t.Helper()
	root := os.Getenv("BEAN_BENCH_RD02_CLUSTER")
	info, err := os.Lstat(root)
	if !filepath.IsAbs(root) || filepath.Clean(root) != root ||
		!strings.HasPrefix(filepath.Base(root), "bean-rd02-bench.") ||
		err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
		t.Fatal("dispatch baseline requires the private cluster from scripts/bench-rd02-dispatch.sh")
	}
	cfg, err := pgx.ParseConfig(os.Getenv("BEAN_TEST_DATABASE_URL"))
	if err != nil || cfg.Host != "127.0.0.1" || cfg.Database != "postgres" ||
		cfg.User != "bean_fixture" || cfg.Password == "" || len(cfg.Fallbacks) != 0 {
		t.Fatal("dispatch baseline requires the runner's local benchmark database")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	db, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		t.Fatal("could not connect to the isolated benchmark database")
	}
	defer db.Close(ctx)
	var dataDir string
	if err := db.QueryRow(ctx, "SHOW data_directory").Scan(&dataDir); err != nil || dataDir != filepath.Join(root, "db") {
		t.Fatal("dispatch baseline refused a database outside the runner's private cluster")
	}
}
