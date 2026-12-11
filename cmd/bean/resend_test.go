//go:build linux || darwin

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/coding"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/outbox"
	"github.com/jackc/pgx/v5"
)

func TestRetrySavedCodingResult(t *testing.T) {
	f := codingProject(t)
	sel, _ := codePlan(t, f)
	f.call(f.main, "", "delegate", "1", sel.Digest)
	ctx := t.Context()
	c := client.Client{Addr: f.addr, Token: f.worker}
	var job domain.Work
	if err := c.Value(ctx, "POST", "/v1/runs/1/claim", nil, &job); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Call(ctx, "POST", "/v1/runs/1/start", map[string]string{"sha256": job.InputHash}); err != nil {
		t.Fatal(err)
	}
	code := bytes.Replace(job.Input, []byte("day > start && day <= next"), []byte("day >= start && day < next"), 1)
	dir := t.TempDir()
	box, err := outbox.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer box.Close()
	key := outbox.Key{Run: 1, Attempt: job.Attempt}
	p, err := box.Save(key, code)
	if err != nil {
		t.Fatal(err)
	}
	prog, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	retry := func(addr string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, prog, "retry-result", "1", key.Attempt)
		cmd.Dir = t.TempDir()
		cmd.Env = []string{"BEAN_TEST_CLI=1", "BEAN_TOKEN=" + f.worker, "BEAN_ADDR=" + addr, "BEAN_OUTBOX=" + dir}
		return cmd.CombinedOutput()
	}
	kept := func() {
		t.Helper()
		v, e := box.Load(key)
		if e != nil || v.Hash != p.Hash || !bytes.Equal(v.Code, code) {
			t.Fatal("missing pending code", e)
		}
	}
	loss := loseFirstResultReply(t, f.addr)
	if msg, err := retry(loss.addr); err == nil || !strings.Contains(string(msg), "did not receive a complete reply") {
		t.Fatalf("expected dropped receipt: %v %s", err, msg)
	}
	kept()
	loss.mu.Lock()
	first := append([][]byte(nil), loss.bodies...)
	loss.mu.Unlock()
	var r domain.ResultReceipt
	if len(first) != 1 || json.Unmarshal(first[0], &r) != nil || r != (domain.ResultReceipt{Run: 1, Attempt: key.Attempt, Hash: p.Hash, State: "applied"}) {
		t.Fatal("wrong discarded receipt", r)
	}
	if v := f.call(f.main, "", "delivery", "1"); v["candidate_sha256"] != p.Hash || v["actual_path"] != nil {
		t.Fatal("result was not waiting for publication", v)
	}
	f.stop()
	f.start()
	put(t, f.root, coding.Path, "// hand edited\n")
	if msg, err := retry(f.addr); err == nil || !strings.Contains(string(msg), string(domain.Changed)) {
		t.Fatalf("expected writeback conflict: %v %s", err, msg)
	}
	fileIs(t, f.root, coding.Path, "// hand edited\n")
	kept()
	put(t, f.root, coding.Path, string(job.Input))
	raw, err := retry(f.addr)
	var v outbox.Returned
	if err != nil || json.Unmarshal(raw, &v) != nil || v.Receipt.State != "already_applied" {
		t.Fatalf("replay: %v %s", err, raw)
	}
	r.State = "already_applied"
	current := f.call(f.main, "", "delivery", "1")
	if v.Receipt != r || current["issue_state"] != "awaiting_acceptance" || current["accepted_by"] != nil {
		t.Fatal("receipt or business state changed", v.Receipt)
	}
	fileIs(t, f.root, v.Write.Path, string(code))
	fileIs(t, f.root, coding.Path, string(job.Input))
	if _, err := box.Load(key); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("unresolved pending file", err)
	}
	db, err := pgx.Connect(ctx, f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(ctx)
	var delivered, accepted int
	if err := db.QueryRow(ctx, "SELECT count(*) FILTER(WHERE kind='delivered'), count(*) FILTER(WHERE kind='accepted') FROM bean_events WHERE run_id=1").Scan(&delivered, &accepted); err != nil || delivered != 1 || accepted != 0 {
		t.Fatal(delivered, accepted, err)
	}
	t.Logf("attempt=%s first=applied replay=%s sha256=%s delivered=%d accepted=%d", key.Attempt, v.Receipt.State, p.Hash, delivered, accepted)
	// Simulate another worker process still holding the acknowledged bytes.
	if _, err := box.Save(key, code); err != nil {
		t.Fatal(err)
	}
	f.call(f.main, "", "accept", "1", p.Hash)
	put(t, f.root, v.Write.Path, "// edited after signing\n")
	if msg, err := retry(f.addr); err == nil || !strings.Contains(string(msg), string(domain.Changed)) {
		t.Fatalf("expected changed signed file: %v %s", err, msg)
	}
	kept()
	fileIs(t, f.root, v.Write.Path, "// edited after signing\n")
	// The signature still attests to the earlier bytes.
	if got := f.call(f.main, "", "delivery", "1"); got["accepted_sha256"] != p.Hash || got["actual_file"] != nil {
		t.Fatal(got)
	}
}
