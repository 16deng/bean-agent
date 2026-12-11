//go:build linux || darwin

package main

import (
	"bytes"
	"errors"
	"testing"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/coding"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func checkedJob(t *testing.T, f *fixture) (domain.Work, string, client.Client) {
	t.Helper()
	_, old, c := claimCodingJob(t, f)
	if _, e := c.StartWork(t.Context(), 1, old.Attempt, old.InputHash); e != nil {
		t.Fatal(e)
	}
	f.call(f.main, "", "lost", "1", old.Attempt)
	r := f.call(f.owner, "", "retry-checked", "1", old.Attempt, old.InputHash, "--stopped", "synthetic worker stopped; no project changes")
	return old, r["next_attempt_id"].(string), c
}

func TestOldDispatcherCannotCreateRunDuringReplacement(t *testing.T) {
	f := codingProject(t)
	old, next, c := checkedJob(t, f)
	ctx := t.Context()
	db, err := pgx.Connect(ctx, f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(ctx)
	check := func() {
		t.Helper()
		// Older services issue this insert after checking only the states they know.
		_, err := db.Exec(ctx, `INSERT INTO bean_runs(revision,input_body,input_digest)
			SELECT revision,input_body,input_digest FROM bean_runs WHERE id=1`)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "55000" {
			t.Fatalf("unresolved replacement allowed legacy dispatch: %v", err)
		}
	}
	check()
	if _, err = c.Call(ctx, "POST", "/v1/runs/1/attempts/"+next+"/claim", nil); err != nil {
		t.Fatal(err)
	}
	check()
	if _, err = c.StartWork(ctx, 1, next, old.InputHash); err != nil {
		t.Fatal(err)
	}
	check()
	var runs int
	if err = db.QueryRow(ctx, "SELECT count(*) FROM bean_runs").Scan(&runs); err != nil || runs != 1 {
		t.Fatal(err, runs)
	}
}

func TestOnlyCheckedReplacementWrites(t *testing.T) {
	f := codingProject(t)
	old, next, c := checkedJob(t, f)
	ctx := t.Context()
	base := "/v1/runs/1/"
	claim := base + "attempts/" + next + "/claim"
	fix := bytes.Replace(old.Input, []byte("day > start && day <= next"), []byte("day >= start && day < next"), 1)
	late := bytes.Replace(old.Input, []byte("day > start && day <= next"), []byte("start <= day && day < next"), 1)
	if _, e := c.Call(ctx, "POST", base+"claim", nil); e != domain.WrongAttempt {
		t.Fatal("unscoped claim", e)
	}
	if _, e := c.Call(ctx, "POST", base+"attempts/"+old.Attempt+"/claim", nil); e != domain.WrongAttempt {
		t.Fatal("old claim", e)
	}
	put(t, f.root, coding.Path, "// changed before claim\n")
	if _, e := c.Call(ctx, "POST", claim, nil); e != domain.Changed {
		t.Fatal("claimed changed source", e)
	}
	put(t, f.root, coding.Path, string(old.Input))
	var w domain.Work
	if e := c.Value(ctx, "POST", claim, nil, &w); e != nil || w.Attempt != next || w.Run != old.Run || !bytes.Equal(w.Input, old.Input) {
		t.Fatal(w, e)
	}
	if _, e := c.Call(ctx, "POST", base+"start", map[string]string{"sha256": w.InputHash}); e != domain.WrongAttempt {
		t.Fatal("unscoped start", e)
	}
	if _, e := c.StartWork(ctx, 1, old.Attempt, w.InputHash); e != domain.WrongAttempt {
		t.Fatal("old start", e)
	}
	put(t, f.root, coding.Path, "// changed before start\n")
	if _, e := c.StartWork(ctx, 1, next, w.InputHash); e != domain.Changed {
		t.Fatal("started changed source", e)
	}
	put(t, f.root, coding.Path, string(old.Input))
	if _, e := c.StartWork(ctx, 1, next, w.InputHash); e != nil {
		t.Fatal(e)
	}
	if _, e := c.Call(ctx, "POST", base+"complete", map[string][]byte{"candidate": late}); e != domain.WrongAttempt {
		t.Fatal("unscoped complete", e)
	}
	if _, e := c.Report(ctx, 1, old.Attempt, domain.Hash(late), late); e != domain.WrongAttempt {
		t.Fatal("late result changed active work", e)
	}
	hash := domain.Hash(fix)
	if r, e := c.Report(ctx, 1, next, hash, fix); e != nil || r.State != "applied" {
		t.Fatal(r, e)
	}
	if _, e := c.Call(ctx, "POST", base+"publish", nil); e != domain.WrongAttempt {
		t.Fatal("unscoped publish", e)
	}
	if _, e := c.PublishCode(ctx, 1, old.Attempt, hash); e != domain.WrongAttempt {
		t.Fatal("old publish", e)
	}
	if r, e := c.PublishCode(ctx, 1, next, hash); e != nil || r.Path != domain.CodingFile(1) {
		t.Fatal(r, e)
	}
	desk := f.call(f.main, "", "desk")
	pending, ok := desk["pending"].([]any)
	if !ok || len(pending) != 1 {
		t.Fatalf("published replacement missing from the desk: %v", desk)
	}
	item, ok := pending[0].(map[string]any)
	if !ok || item["run_id"] != float64(old.Run) || item["candidate_sha256"] != hash || item["actual_path"] != domain.CodingFile(old.Run) {
		t.Fatalf("desk showed a different delivery: %v", desk)
	}
	f.call(f.main, "", "accept", "1", hash)
	f.stop()
	f.start()
	c.Addr = f.addr
	if _, e := c.Report(ctx, 1, old.Attempt, domain.Hash(late), late); e != domain.WrongAttempt {
		t.Fatal(e)
	}
	var actual domain.Inspection
	m := client.Client{Addr: f.addr, Token: f.main}
	if e := m.Value(ctx, "GET", "/v1/threads/ledger/deliveries/1", nil, &actual); e != nil || actual.Attempt != next || actual.AcceptedHash != hash || !bytes.Equal(actual.File, fix) || len(actual.RetryChecks) != 1 || actual.Tests == nil || actual.Tests.Before.Exit != 1 || actual.Tests.After.Exit != 0 {
		t.Fatal(actual.Delivery, e)
	}
	fileIs(t, f.root, coding.Path, string(old.Input))
	db, e := pgx.Connect(ctx, f.dsn)
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close(ctx)
	var started, delivered, accepted int
	if e = db.QueryRow(ctx, "SELECT count(*) FILTER(WHERE kind='started'),count(*) FILTER(WHERE kind='delivered'),count(*) FILTER(WHERE kind='accepted') FROM bean_events WHERE run_id=1").Scan(&started, &delivered, &accepted); e != nil || started != 2 || delivered != 1 || accepted != 1 {
		t.Fatal(e, started, delivered, accepted)
	}
	t.Logf("old=%s new=%s SHA=%s starts=%d deliveries=%d signatures=%d", old.Attempt, next, hash, started, delivered, accepted)
}
