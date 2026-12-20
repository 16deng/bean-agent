//go:build linux || darwin

package main

import (
	"bytes"
	"os"
	"os/exec"
	"testing"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/coding"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

func TestRetiredCodingResultIsOnlyArchived(t *testing.T) {
	f := codingProject(t)
	old, next, c := checkedJob(t, f)
	ctx := t.Context()
	code := bytes.Replace(old.Input, []byte("day > start && day <= next"), []byte("start <= day && day < next"), 1)
	hash := domain.Hash(code)
	send := func(c client.Client, k string, b []byte) error {
		r, e := c.Report(ctx, 1, k, domain.Hash(b), b)
		if r.State != "" {
			t.Errorf("issued current receipt for late code: %+v", r)
		}
		return e
	}
	if e := send(client.Client{Addr: f.addr, Token: f.main}, old.Attempt, code); e != domain.Denied {
		t.Fatal(e)
	}
	if e := send(c, "unknown", code); e != domain.WrongAttempt {
		t.Fatal(e)
	}
	if e := send(c, old.Attempt, []byte("arbitrary unselected text")); e != domain.WrongAttempt {
		t.Fatal(e)
	}
	if _, e := c.Call(ctx, "PUT", "/v1/runs/1/attempts/"+old.Attempt+"/complete", map[string]any{"candidate": code, "sha256": old.InputHash}); e != domain.BadArtifact {
		t.Fatal("archived bytes under the wrong digest", e)
	}
	out := make(chan error, 8)
	for range 8 {
		go func() { out <- send(c, old.Attempt, code) }()
	}
	for range 8 {
		if e := <-out; e != domain.LateArchived {
			t.Fatal(e)
		}
	}
	f.stop()
	f.start()
	c.Addr = f.addr
	if e := send(c, old.Attempt, code); e != domain.LateArchived {
		t.Fatal(e)
	}
	db, e := pgx.Connect(ctx, f.dsn)
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close(ctx)
	var got []byte
	var n int
	var versions int
	if e = db.QueryRow(ctx, "SELECT source,(SELECT count(*) FROM bean_late_results),(SELECT count(*) FROM bean_events WHERE kind IN ('accepted','delivered')) FROM bean_late_results WHERE run_id=1 AND attempt_id=$1 AND digest=$2", old.Attempt, hash).Scan(&got, &n, &versions); e != nil || n != 1 || versions != 0 || !bytes.Equal(got, code) {
		t.Fatal(n, versions, e)
	}
	d := f.call(f.main, "", "delivery", "1")
	if d["attempt_id"] != next || d["run_state"] != "retry_ready" || d["candidate_sha256"] != nil || d["actual_path"] != nil {
		t.Fatal(d)
	}
}

func TestDiscussionOpensExactArchivedCode(t *testing.T) {
	f := codingProject(t)
	old, next, worker := checkedJob(t, f)
	ctx := t.Context()
	v1 := bytes.Replace(old.Input, []byte("day > start && day <= next"), []byte("start <= day && day < next"), 1)
	v2 := bytes.Replace(v1, []byte("start <= day && day < next"), []byte("day >= start && day < next"), 1)
	for _, code := range [][]byte{v1, v2, v1} {
		if _, e := worker.Report(ctx, 1, old.Attempt, domain.Hash(code), code); e != domain.LateArchived {
			t.Fatal(e)
		}
	}
	f.stop()
	f.start()
	m := client.Client{Addr: f.addr, Token: f.main}
	var d domain.Inspection
	if err := m.Value(ctx, "GET", "/v1/threads/ledger/deliveries/1", nil, &d); err != nil ||
		d.Attempt != next || d.OutputHash != "" || len(d.RetryChecks) != 1 || d.RetryChecks[0].ArchivedHash != domain.Hash(v2) {
		t.Fatal(d.Delivery, d.RetryChecks, err)
	}
	prog, e := os.Executable()
	if e != nil {
		t.Fatal(e)
	}
	for i, code := range [][]byte{v1, v2} {
		cmd := exec.CommandContext(ctx, prog, "open-late", "1", old.Attempt, domain.Hash(code))
		cmd.Env = []string{"BEAN_TEST_CLI=1", "BEAN_TOKEN=" + []string{f.main, f.owner}[i], "BEAN_ADDR=" + f.addr}
		got, e := cmd.Output()
		if e != nil || !bytes.Equal(got, code) {
			t.Fatal("archived source differs", e)
		}
	}
	worker.Addr = f.addr
	hash := domain.Hash(v2)
	if got, e := worker.ArchivedCode(ctx, 1, old.Attempt, hash); got != nil || e != domain.Denied {
		t.Fatal("worker read historical source", e)
	}
	for _, key := range []struct {
		run           int
		attempt, hash string
	}{{2, old.Attempt, hash}, {1, next, hash}, {1, old.Attempt, domain.Hash(nil)}} {
		if got, e := m.ArchivedCode(ctx, key.run, key.attempt, key.hash); got != nil || e != domain.Missing {
			t.Fatal("incorrect archive selected", e)
		}
	}
	fileIs(t, f.root, coding.Path, string(old.Input))
}
