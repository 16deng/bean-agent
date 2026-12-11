//go:build linux || darwin

package main

import (
	"bytes"
	"testing"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/coding"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

func claimCodingJob(t *testing.T, f *fixture) (domain.Selection, domain.Work, client.Client) {
	t.Helper()
	sel, _ := codePlan(t, f)
	f.call(f.main, "", "delegate", "1", sel.Digest, "--key", "march-fix")
	c := client.Client{Addr: f.addr, Token: f.worker}
	var job domain.Work
	if e := c.Value(t.Context(), "POST", "/v1/runs/1/claim", nil, &job); e != nil || !domain.ValidRequestKey(job.Attempt) {
		t.Fatal("claim", e)
	}
	return sel, job, c
}

func TestLostCodingAttemptNeedsCheck(t *testing.T) {
	f := codingProject(t)
	sel, job, c := claimCodingJob(t, f)
	ctx := t.Context()
	f.call(f.main, "invalid_state", "lost", "1", job.Attempt)
	if _, e := c.Call(ctx, "POST", "/v1/runs/1/start", map[string]string{"sha256": job.InputHash}); e != nil {
		t.Fatal(e)
	}
	f.call(f.worker, "scope_denied", "lost", "1", job.Attempt)
	f.call(f.main, "attempt_mismatch", "lost", "1", "other")
	lost := f.call(f.main, "", "lost", "1", job.Attempt)
	if lost["run_state"] != "needs_check" || lost["attempt_id"] != job.Attempt || lost["issue_state"] != "open" {
		t.Fatal(lost)
	}
	f.stop()
	f.start()
	c.Addr = f.addr
	f.call(f.owner, "", "lost", "1", job.Attempt)
	seen := f.call(f.main, "", "delivery", "1")
	if seen["run_state"] != "needs_check" || seen["actual_path"] != nil || seen["candidate_sha256"] != nil {
		t.Fatal(seen)
	}
	f.call(f.main, "invalid_state", "delegate", "1", sel.Digest, "--key", "replacement")
	f.call(f.main, "invalid_state", "delegate", "1", sel.Digest)
	if replay := f.call(f.main, "", "delegate", "1", sel.Digest, "--key", "march-fix"); replay["run_id"] != 1.0 {
		t.Fatal(replay)
	}
	code := bytes.Replace(job.Input, []byte("day > start && day <= next"), []byte("day >= start && day < next"), 1)
	if _, e := c.Report(ctx, 1, job.Attempt, domain.Hash(code), code); e != domain.WrongState {
		t.Fatal("accepted late result", e)
	}
	for _, x := range []struct {
		action string
		body   any
	}{
		{"claim", nil}, {"start", map[string]string{"sha256": job.InputHash}}, {"complete", map[string][]byte{"candidate": code}}, {"publish", nil},
	} {
		if _, e := c.Call(ctx, "POST", "/v1/runs/1/"+x.action, x.body); e != domain.WrongState {
			t.Fatal(x.action, e)
		}
	}
	if stats := f.call(f.main, "", "status"); stats["run_count"] != 1.0 {
		t.Fatal(stats)
	}
	fileIs(t, f.root, coding.Path, string(job.Input))
	db, e := pgx.Connect(ctx, f.dsn)
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close(ctx)
	var holds, starts, deliveries int
	if e = db.QueryRow(ctx, "SELECT count(*) FILTER (WHERE kind='needs_check' AND actor='main' AND detail=$1), count(*) FILTER (WHERE kind='started'), count(*) FILTER (WHERE kind='delivered') FROM bean_events WHERE run_id=1", job.Attempt).Scan(&holds, &starts, &deliveries); e != nil || holds != 1 || starts != 1 || deliveries != 0 {
		t.Fatal(e, holds, starts, deliveries)
	}
	t.Logf("Run 1 attempt %s, needs_check events=%d starts=%d deliveries=%d", job.Attempt, holds, starts, deliveries)
}
