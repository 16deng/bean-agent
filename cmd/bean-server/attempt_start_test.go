//go:build linux || darwin

package main

import (
	"testing"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

func TestStartOnlyClaimedCodingAttempt(t *testing.T) {
	f := codingProject(t)
	_, job, worker := claimCodingJob(t, f)
	m := client.Client{Addr: f.addr, Token: f.main}
	ctx := t.Context()
	start := func(c client.Client, attempt, hash string) (d domain.Delivery, err error) {
		err = c.Value(ctx, "POST", "/v1/runs/1/attempts/"+attempt+"/start", map[string]string{"sha256": hash}, &d)
		return
	}
	if _, err := start(m, job.Attempt, job.InputHash); err != domain.Denied {
		t.Fatal(err)
	}
	if _, err := start(worker, "old", job.InputHash); err != domain.WrongAttempt {
		t.Fatal(err)
	}
	if _, err := start(worker, job.Attempt, domain.Hash(nil)); err != domain.BadArtifact {
		t.Fatal(err)
	}
	if d := f.call(f.main, "", "delivery", "1"); d["run_state"] != "preparing" {
		t.Fatal(d)
	}
	d, err := start(worker, job.Attempt, job.InputHash)
	if err != nil || d.Run != job.Run || d.Attempt != job.Attempt || d.InputHash != job.InputHash || d.RunState != "running" {
		t.Fatal(d, err)
	}
	if _, err := start(worker, job.Attempt, job.InputHash); err != domain.WrongState {
		t.Fatal("repeated start grant", err)
	}
	db, err := pgx.Connect(ctx, f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(ctx)
	var n int
	if err = db.QueryRow(ctx, "SELECT count(*) FROM bean_events WHERE kind='started' AND run_id=1").Scan(&n); err != nil || n != 1 {
		t.Fatal(n, err)
	}
}
