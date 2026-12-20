//go:build linux || darwin

package main

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/coding"
	"github.com/16deng/bean-agent/internal/control"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/store/postgres"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func publishReviewVersion(t *testing.T, f *fixture, id string, expr string, publish bool) (string, string, []byte) {
	t.Helper()
	c := client.Client{Addr: f.addr, Token: f.worker}
	ctx := t.Context()
	path := "/v1/runs/" + id + "/"
	var w domain.Work
	if err := c.Value(ctx, "POST", path+"claim", nil, &w); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Call(ctx, "POST", path+"start", map[string]string{"sha256": w.InputHash}); err != nil {
		t.Fatal(err)
	}
	candidate := bytes.Replace(w.Input, []byte("day > start && day <= next"), []byte(expr), 1)
	if _, err := c.Call(ctx, "POST", path+"complete", map[string][]byte{"candidate": candidate}); err != nil {
		t.Fatal(err)
	}
	if publish {
		f.call(f.worker, "", "publish", id)
	}
	return w.Attempt, domain.Hash(candidate), candidate
}
func TestReviewOwnerWorkflow(t *testing.T) {
	f := codingProject(t)
	draft := f.call(f.main, "", "draft-code", "main", "--review-owner")
	planHash := draft["sha256"].(string)
	if draft["spec"].(map[string]any)["reviewer"] != "owner" || planHash == domain.CodingSpec("main").Digest() {
		t.Fatal("reviewer was not frozen")
	}
	f.call(f.main, "plan_not_approved", "delegate", "1", planHash)
	f.call(f.owner, "", "approve", "1", planHash)
	db, err := pgx.Connect(t.Context(), f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(t.Context())
	for _, view := range []string{"bean_task_specs", "bean_specs", "bean_plan_revisions", "bean_revisions"} {
		var count int
		if err = db.QueryRow(t.Context(), "SELECT count(*) FROM "+view+" WHERE revision=1").Scan(&count); err != nil || count != 0 {
			t.Fatalf("old service view %s can expose review-scoped plan: %v %d", view, err, count)
		}
	}
	for _, id := range []string{"1", "2"} {
		f.call(f.main, "", "delegate", "1", planHash)
		attempt, hash, _ := publishReviewVersion(t, f, id, "day >= start && day < next", true)
		f.call(f.main, "review_required", "accept", id, hash)
		for _, key := range []string{f.main, f.worker} {
			f.call(key, "scope_denied", "review-input", id, attempt, hash)
			f.call(key, "scope_denied", "review", id, attempt, hash, "approved", "reason", "checks")
		}
		f.call(f.owner, "stale_revision", "review-input", id, "wrong", hash)
		f.call(f.owner, "stale_revision", "review-input", id, attempt, domain.Hash(nil))
		input := f.call(f.owner, "", "review-input", id, attempt, hash)
		code, e := base64.StdEncoding.DecodeString(input["candidate"].(string))
		if e != nil || domain.Hash(code) != hash || fmt.Sprint(input["goal"]) != coding.Goal || input["test_suite_sha256"] != coding.SuiteHash() || input["knowledge_text"] != nil {
			t.Fatal("incomplete or overbroad review input", e)
		}
		decision := "approved"
		if id == "1" {
			decision = "changes_requested"
		}
		f.call(f.owner, "invalid_request", "review", id, attempt, hash, decision, " ", "tests")
		review := f.call(f.owner, "", "review", id, attempt, hash, decision, "looked at this version", "Go suite")
		f.call(f.owner, "", "review", id, attempt, hash, decision, "looked at this version", "Go suite")
		f.call(f.owner, "idempotency_conflict", "review", id, attempt, hash, decision, "changed reason", "Go suite")
		if review["candidate_sha256"] != hash || review["attempt_id"] != attempt {
			t.Fatal(review)
		}
		if id == "1" {
			f.call(f.main, "review_required", "accept", id, hash)
			if f.call(f.main, "", "status")["run_count"] != 1.0 {
				t.Fatal("review dispatched work")
			}
			f.stop()
			f.start()
			if f.call(f.main, "", "review-status", id)["verdict"] != "changes_requested" {
				t.Fatal("lost rejection")
			}
		} else {
			f.call(f.owner, "scope_denied", "accept", id, hash)
			if f.call(f.main, "", "accept", id, hash)["accepted_sha256"] != hash {
				t.Fatal("unsigned delivery")
			}
		}
	}
}

func TestReworkPreservesIssueAndExactVersions(t *testing.T) {
	f := codingProject(t)
	draft := f.call(f.main, "", "draft-code", "main", "--review-owner")
	planSHA := draft["sha256"].(string)
	f.call(f.owner, "", "approve", "1", planSHA)
	first := f.call(f.main, "", "delegate", "1", planSHA)
	pending := func(token string) []any {
		t.Helper()
		return f.call(token, "", "desk")["pending"].([]any)
	}
	attemptA, hashA, candidateA := publishReviewVersion(t, f, "1", "!(day < start || day >= next)", false)
	f.call(f.main, "invalid_state", "rework", "1", attemptA, hashA)
	input := f.call(f.owner, "", "review-input", "1", attemptA, hashA)
	code, err := base64.StdEncoding.DecodeString(input["candidate"].(string))
	if err != nil || !bytes.Equal(code, candidateA) || domain.Hash(code) != hashA {
		t.Fatalf("pre-publish review input does not match completed A: %v", err)
	}
	review := f.call(f.owner, "", "review", "1", attemptA, hashA, "changes_requested", "use the direct half-open bound expression", "review of the completed A source")
	if review["verdict"] != "changes_requested" || review["attempt_id"] != attemptA || review["candidate_sha256"] != hashA {
		t.Fatal(review)
	}
	f.call(f.main, "artifact_pending", "accept", "1", hashA)
	f.call(f.main, "artifact_pending", "rework", "1", attemptA, hashA)
	db, err := pgx.Connect(t.Context(), f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(t.Context())
	assertIssueOnA := func() {
		t.Helper()
		var activeRun int
		if err := db.QueryRow(t.Context(), "SELECT run_id FROM bean_issues WHERE id=$1", int(first["issue_id"].(float64))).Scan(&activeRun); err != nil || activeRun != 1 {
			t.Fatalf("blocked rework must leave the Issue on A: run=%d, err=%v", activeRun, err)
		}
	}
	assertIssueOnA()
	f.call(f.worker, "", "publish", "1")
	written := f.call(f.main, "", "delivery", "1")
	data, err := base64.StdEncoding.DecodeString(written["actual_file"].(string))
	if err != nil || written["write_state"] != "written" || written["actual_path"] != domain.CodingFile(1) || !bytes.Equal(data, candidateA) {
		t.Fatalf("writeback does not match reviewed A: %v", err)
	}
	if got := pending(f.main); len(got) != 0 {
		t.Fatalf("returned A is awaiting acceptance: %v", got)
	}

	actualPath := filepath.Join(f.root, domain.CodingFile(1))
	backup := actualPath + ".rework-test-backup"
	if err := os.Rename(actualPath, backup); err != nil {
		t.Fatal(err)
	}
	f.call(f.main, "artifact_pending", "rework", "1", attemptA, hashA)
	assertIssueOnA()
	if _, err := os.Lstat(actualPath); !os.IsNotExist(err) {
		t.Fatalf("rework must leave the missing artifact absent: %v", err)
	}
	changed := append(bytes.Clone(candidateA), '\n')
	if err := os.WriteFile(actualPath, changed, 0600); err != nil {
		t.Fatal(err)
	}
	f.call(f.main, "artifact_pending", "rework", "1", attemptA, hashA)
	assertIssueOnA()
	if got, err := os.ReadFile(actualPath); err != nil || !bytes.Equal(got, changed) {
		t.Fatalf("rework must leave the changed artifact untouched: %v", err)
	}
	if err := os.Rename(backup, actualPath); err != nil {
		t.Fatal(err)
	}

	f.call(f.main, "review_required", "accept", "1", hashA)
	f.call(f.owner, "scope_denied", "rework", "1", attemptA, hashA)
	f.call(f.worker, "scope_denied", "rework", "1", attemptA, hashA)
	f.call(f.main, "stale_revision", "rework", "1", "wrong", hashA)
	f.call(f.main, "", "comment", "please correct the expression")
	if f.call(f.main, "", "status")["run_count"] != 1.0 {
		t.Fatal("review or comment requested execution")
	}
	results := make(chan struct {
		receipt domain.Delivery
		err     error
	}, 2)
	for range 2 {
		go func() {
			var d domain.Delivery
			e := (client.Client{Addr: f.addr, Token: f.main}).Value(t.Context(), "POST", "/v1/threads/ledger/deliveries/1/rework", map[string]string{"attempt_id": attemptA, "candidate_sha256": hashA}, &d)
			results <- struct {
				receipt domain.Delivery
				err     error
			}{d, e}
		}()
	}
	var next domain.Delivery
	for range 2 {
		r := <-results
		if r.err != nil || r.receipt.Run != 2 || r.receipt.Issue != int(first["issue_id"].(float64)) || r.receipt.RunState != "queued" || r.receipt.InputHash != first["input_sha256"] {
			t.Fatal(r)
		}
		next = r.receipt
	}
	f.call(f.main, "plan_not_approved", "accept", "1", hashA)
	f.call(f.worker, "plan_not_approved", "publish", "1")
	if err := os.Remove(actualPath); err != nil {
		t.Fatal(err)
	}
	attemptB, hashB, candidateB := publishReviewVersion(t, f, "2", "day >= start && day < next", true)
	if attemptA == attemptB || hashA == hashB {
		t.Fatal("expected two distinct versions")
	}
	f.call(f.main, "review_required", "accept", "2", hashB)
	f.call(f.owner, "stale_revision", "review", "2", attemptA, hashA, "approved", "old review", "old evidence")
	if got := pending(f.main); len(got) != 0 {
		t.Fatalf("unreviewed B is awaiting acceptance: %v", got)
	}
	f.call(f.owner, "", "review", "2", attemptB, hashB, "approved", "direct bounds verified", "source B and real Go tests")
	got := pending(f.main)
	if len(got) != 1 || len(pending(f.owner)) != 0 {
		t.Fatalf("only the designated acceptor should see B: %v", got)
	}
	item := got[0].(map[string]any)
	if item["issue_id"] != first["issue_id"] || item["run_id"] != float64(2) || item["revision"] != float64(1) || item["candidate_sha256"] != hashB || item["actual_path"] != domain.CodingFile(2) {
		t.Fatalf("pending delivery is not the reviewed B: %v", item)
	}

	pathB := filepath.Join(f.root, domain.CodingFile(2))
	if err := os.Remove(pathB); err != nil {
		t.Fatal(err)
	}
	if got := f.call(f.main, "", "delivery", "2")["actual_file"]; got != nil && got != "" {
		t.Fatalf("live B must not serve database bytes when its actual file is missing: %v", got)
	}
	f.call(f.main, "artifact_pending", "accept", "2", hashB)
	if err := os.WriteFile(pathB, candidateB, 0600); err != nil {
		t.Fatal(err)
	}
	t.Run("open archived delivery without Host", func(t *testing.T) {
		pool, err := pgxpool.New(t.Context(), f.dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer pool.Close()
		handler, err := control.New(&postgres.Store{Pool: pool}, f.owner, f.main, f.worker, nil)
		if err != nil {
			t.Fatal(err)
		}
		server := httptest.NewServer(handler)
		defer server.Close()
		addr := server.Listener.Addr().String()

		prog, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		display := exec.CommandContext(t.Context(), prog, "open", "1")
		display.Env = []string{"BEAN_TEST_CLI=1", "BEAN_TOKEN=" + f.main, "BEAN_ADDR=" + addr}
		rendered, err := display.Output()
		if err != nil || !bytes.Equal(rendered, candidateA) || domain.Hash(rendered) != hashA {
			t.Fatalf("no-Host bean open 1: got sha256 %s, want %s: %v", domain.Hash(rendered), hashA, err)
		}

		// B is still active and its exact file exists, but this listener has no Host.
		c := client.Client{Addr: addr, Token: f.main}
		var live map[string]any
		if err := c.Value(t.Context(), "GET", "/v1/threads/ledger/deliveries/2", nil, &live); err != nil {
			t.Fatal(err)
		}
		if live["run_id"] != float64(2) || live["candidate_sha256"] != hashB || live["actual_path"] != domain.CodingFile(2) || live["write_state"] != "written" {
			t.Fatal("no-Host response did not identify the written B delivery")
		}
		if _, present := live["actual_file"]; present {
			t.Fatal("no-Host delivery must omit actual_file for active B")
		}
	})
	sourcePath := filepath.Join(f.root, domain.CodingSpec("main").Path)
	original, err := os.ReadFile(sourcePath)
	if err != nil || domain.Hash(original) != next.InputHash {
		t.Fatalf("publishing B must preserve the original input: %v", err)
	}
	changedSource := append(bytes.Clone(original), '\n')
	if err := os.WriteFile(sourcePath, changedSource, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := (client.Client{Addr: f.addr, Token: f.main}).Call(t.Context(), "POST", "/v1/runs/2/accept", map[string]string{"sha256": hashB}); err == nil {
		t.Fatal("B must not be signed after its preimage changes")
	}
	if got, err := os.ReadFile(sourcePath); err != nil || !bytes.Equal(got, changedSource) {
		t.Fatalf("blocked signature must leave the changed input untouched: %v", err)
	}
	if err := os.WriteFile(sourcePath, original, 0600); err != nil {
		t.Fatal(err)
	}
	f.call(f.main, "", "accept", "2", hashB)
	if got := pending(f.main); len(got) != 0 {
		t.Fatalf("signed B is still awaiting acceptance: %v", got)
	}
	expected := []struct {
		id        string
		sha256    string
		candidate []byte
	}{
		{"1", hashA, candidateA},
		{"2", hashB, candidateB},
	}
	f.stop()
	f.start()
	prog, err := os.Executable()
	if err != nil {
		t.Fatal("could not locate the CLI test binary")
	}
	assertOpen := func(id string, want []byte) {
		t.Helper()
		display := exec.CommandContext(t.Context(), prog, "open", id)
		display.Env = []string{"BEAN_TEST_CLI=1", "BEAN_TOKEN=" + f.main, "BEAN_ADDR=" + f.addr}
		rendered, err := display.Output()
		if err != nil || !bytes.Equal(rendered, want) {
			t.Fatalf("bean open %s: got sha256 %s, want %s: %v", id, domain.Hash(rendered), domain.Hash(want), err)
		}
	}
	for _, run := range expected {
		id := run.id
		history := f.call(f.main, "", "review-versions", id)
		versions := history["versions"].([]any)
		if len(versions) != 2 || history["issue_id"] != first["issue_id"] {
			t.Fatal(history)
		}
		a := versions[0].(map[string]any)
		b := versions[1].(map[string]any)
		if a["verdict"] != "changes_requested" || a["reason"] != "use the direct half-open bound expression" || a["candidate_sha256"] != hashA || b["verdict"] != "approved" || b["candidate_sha256"] != hashB || b["issue_state"] != "accepted" {
			t.Fatal(history)
		}
		v := f.call(f.main, "", "delivery", id)
		encoded, _ := v["actual_file"].(string)
		data, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil || v["actual_path"] == "" || !bytes.Equal(data, run.candidate) || v["candidate_sha256"] != run.sha256 {
			t.Fatalf("run %s: delivery does not match reviewed sha256 %s", id, run.sha256)
		}
		assertOpen(id, data)
	}
	replay := f.call(f.main, "", "rework", "1", attemptA, hashA)
	if replay["run_id"] != float64(next.Run) || replay["run_state"] != "queued" {
		t.Fatal(replay)
	}
	if _, err := os.Lstat(actualPath); !os.IsNotExist(err) {
		t.Fatalf("inspection and replay must leave the missing artifact absent: %v", err)
	}
	if err := os.WriteFile(actualPath, changed, 0600); err != nil {
		t.Fatal(err)
	}
	assertOpen("1", candidateA)
	assertOpen("2", candidateB)
	if got, err := os.ReadFile(actualPath); err != nil || !bytes.Equal(got, changed) {
		t.Fatalf("historical inspection must leave the modified file untouched: %v", err)
	}
	var issues, runs, enqueues, reviews, signs int
	err = db.QueryRow(t.Context(), "SELECT (SELECT count(*) FROM bean_issues),(SELECT count(*) FROM bean_runs),(SELECT count(*) FROM bean_events WHERE kind='queued'),(SELECT count(*) FROM bean_reviews),(SELECT count(*) FROM bean_events WHERE kind='accepted')").Scan(&issues, &runs, &enqueues, &reviews, &signs)
	if err != nil || issues != 1 || runs != 2 || enqueues != 2 || reviews != 2 || signs != 1 {
		t.Fatal(issues, runs, enqueues, reviews, signs, err)
	}
	t.Logf("same issue %v: two runs, two reviews, one signature; A %s, B %s", first["issue_id"], hashA, hashB)
}
