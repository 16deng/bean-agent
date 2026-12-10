//go:build linux || darwin

package main

import (
	"bytes"
	"testing"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

func TestOneCodingResultPerAttempt(t *testing.T) {
	f := codingProject(t)
	sel, _ := codePlan(t, f)
	f.call(f.main, "", "delegate", "1", sel.Digest)
	ctx := t.Context()
	w := client.Client{Addr: f.addr, Token: f.worker}
	var job domain.Work
	if err := w.Value(ctx, "POST", "/v1/runs/1/claim", nil, &job); err != nil || !domain.ValidRequestKey(job.Attempt) {
		t.Fatal(job.Attempt, err)
	}
	code := bytes.Replace(job.Input, []byte("day > start && day <= next"), []byte("day >= start && day < next"), 1)
	hash := domain.Hash(code)
	body := func(b []byte) any { return map[string]any{"candidate": b, "sha256": domain.Hash(b)} }
	base := "/v1/runs/1/attempts/"
	path := base + job.Attempt + "/complete"
	if _, e := w.Call(ctx, "PUT", path, body(code)); e != domain.WrongState {
		t.Fatal("before start", e)
	}
	if _, e := w.Call(ctx, "POST", "/v1/runs/1/start", map[string]string{"sha256": job.InputHash}); e != nil {
		t.Fatal(e)
	}
	if _, e := w.Call(ctx, "PUT", base+"wrong/complete", body(code)); e != domain.WrongAttempt {
		t.Fatal("other attempt", e)
	}
	if _, e := w.Call(ctx, "PUT", path, map[string]any{"candidate": code, "sha256": job.InputHash}); e != domain.BadArtifact {
		t.Fatal("wrong digest", e)
	}
	if _, e := w.Call(ctx, "PUT", path, body(job.Input)); e != domain.BadArtifact {
		t.Fatal("failing code", e)
	}
	if _, e := (client.Client{Addr: f.addr, Token: f.main}).Call(ctx, "PUT", path, body(code)); e != domain.Denied {
		t.Fatal("main sent worker result", e)
	}
	type answer struct {
		r domain.ResultReceipt
		e error
	}
	out := make(chan answer, 2)
	for range 2 {
		go func() {
			var r domain.ResultReceipt
			e := w.Value(ctx, "PUT", path, body(code), &r)
			out <- answer{r, e}
		}()
	}
	seen := map[string]int{}
	for range 2 {
		a := <-out
		if a.e != nil || a.r.Run != 1 || a.r.Attempt != job.Attempt || a.r.Hash != hash {
			t.Fatal(a)
		}
		seen[a.r.State]++
	}
	if seen["applied"] != 1 || seen["already_applied"] != 1 {
		t.Fatal(seen)
	}
	f.stop()
	f.start()
	w.Addr = f.addr
	var replay domain.ResultReceipt
	if e := w.Value(ctx, "PUT", path, body(code), &replay); e != nil || replay.State != "already_applied" || replay.Attempt != job.Attempt || replay.Hash != hash {
		t.Fatal(replay, e)
	}
	if _, e := w.Call(ctx, "PUT", path, body(job.Input)); e != domain.BadArtifact {
		t.Fatal("replaced committed result", e)
	}
	db, e := pgx.Connect(ctx, f.dsn)
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close(ctx)
	var events int
	if e = db.QueryRow(ctx, "SELECT count(*) FROM bean_events WHERE kind='delivered' AND run_id=1").Scan(&events); e != nil || events != 1 {
		t.Fatal(events, e)
	}
	actual := f.call(f.main, "", "delivery", "1")
	if actual["candidate_sha256"] != hash || actual["issue_state"] != "awaiting_acceptance" || actual["actual_path"] != nil {
		t.Fatal(actual)
	}
	t.Logf("Run %d attempt %s, first=applied replay=%s, SHA-256 %s, deliveries=%d", replay.Run, job.Attempt, replay.State, hash, events)
}
