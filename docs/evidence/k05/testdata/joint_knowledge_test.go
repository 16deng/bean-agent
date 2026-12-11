//go:build linux || darwin

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"testing"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/coding"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

// This synthetic worker exits after reading the note without reporting a result.
func TestK05OriginalWorker(t *testing.T) {
	if os.Getenv("BEAN_K05_ORIGINAL_WORKER") != "1" {
		t.Skip("synthetic worker subprocess only")
	}
	w := client.Client{Addr: os.Getenv("BEAN_ADDR"), Token: os.Getenv("BEAN_TOKEN")}
	attempt := os.Getenv("BEAN_K05_ATTEMPT")
	if _, err := w.StartWork(t.Context(), 1, attempt, os.Getenv("BEAN_K05_INPUT_HASH")); err != nil {
		t.Fatal(err)
	}
	note, err := w.Knowledge(t.Context(), 1, attempt, os.Getenv("BEAN_K05_NOTE_HASH"))
	if err != nil {
		t.Fatal(err)
	}
	if err = json.NewEncoder(os.Stdout).Encode(note); err != nil {
		t.Fatal(err)
	}
}

func TestK05CheckedRetryReadsApprovedKnowledgeAndSignsCode(t *testing.T) {
	f := codingProject(t)
	ctx := t.Context()
	text := []byte("\ufeff# 三月账本\r\n月初计入当月，下月月初排除。\r\n")
	hash := domain.Hash(text)
	selection, plan := codePlan(t, f, text)
	if plan.Spec.KnowledgeHash != hash {
		t.Fatal("plan did not pin the original bytes")
	}
	w := client.Client{Addr: f.addr, Token: f.worker}
	m := client.Client{Addr: f.addr, Token: f.main}
	db, err := pgx.Connect(ctx, f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(ctx)

	state := func(run int, want string) {
		t.Helper()
		var got string
		if err := db.QueryRow(ctx, "SELECT state FROM bean_runs WHERE id=$1", run).Scan(&got); err != nil || got != want {
			t.Fatalf("run %d stored state %q, want %q: %v", run, got, want, err)
		}
	}
	claim := func(run int, reserved string) (work domain.Work) {
		t.Helper()
		path := fmt.Sprintf("/v1/runs/%d/claim", run)
		if reserved != "" {
			path = fmt.Sprintf("/v1/runs/%d/attempts/%s/claim", run, reserved)
		}
		if err := w.Value(ctx, "POST", path, nil, &work); err != nil || work.Run != run || !domain.ValidRequestKey(work.Attempt) || work.InputHash != domain.Hash(coding.Baseline) || !bytes.Equal(work.Input, coding.Baseline) || work.Spec.Digest() != selection.Digest {
			t.Fatalf("claim for run %d did not match the selected work: %v", run, err)
		}
		if reserved != "" && work.Attempt != reserved {
			t.Fatalf("claim for run %d moved to another attempt", run)
		}
		return
	}
	deny := func(label string, c client.Client, run int, attempt, digest string, status int, want domain.Fault) {
		t.Helper()
		url := fmt.Sprintf("http://%s/v1/runs/%d/attempts/%s/knowledge/%s", c.Addr, run, attempt, digest)
		req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+c.Token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(io.LimitReader(resp.Body, 1024))
		if err != nil || resp.StatusCode != status || string(bytes.TrimSpace(body)) != fmt.Sprintf(`{"error":%q}`, want) {
			t.Fatalf("%s: want HTTP %d %s as the only response field, got HTTP %d: %v", label, status, want, resp.StatusCode, err)
		}
		t.Logf("%s: HTTP %d %s", label, resp.StatusCode, want)
	}
	read := func(label string, run int, attempt string) {
		t.Helper()
		note, err := w.Knowledge(ctx, run, attempt, hash)
		if err == domain.Missing {
			deny(label, w, run, attempt, hash, http.StatusNotFound, domain.Missing)
		}
		if err != nil {
			t.Fatalf("%s: knowledge read failed: %v", label, err)
		}
		if note != (domain.KnowledgeRead{Run: run, Attempt: attempt, Hash: hash, Text: string(text)}) {
			t.Fatalf("%s: receipt did not contain the exact approved bytes", label)
		}
		t.Logf("%s: HTTP 200 run=%d attempt=%s bytes=%d note_sha256=%s", label, run, attempt, len(text), hash)
	}
	retry := func(work domain.Work, evidence string) string {
		t.Helper()
		if err := m.RecordLoss(ctx, work.Run, work.Attempt, work.InputHash); err != nil {
			t.Fatal(err)
		}
		state(work.Run, "needs_check")
		deny("lost attempt", w, work.Run, work.Attempt, hash, http.StatusNotFound, domain.Missing)
		check := f.call(f.owner, "", "retry-checked", strconv.Itoa(work.Run), work.Attempt, work.InputHash, "--stopped", evidence)
		next, ok := check["next_attempt_id"].(string)
		if !ok || !domain.ValidRequestKey(next) || next == work.Attempt || check["checked_by"] != "owner" || check["previous_attempt_id"] != work.Attempt {
			t.Fatal("invalid synthetic owner retry check", check)
		}
		state(work.Run, "retry_ready")
		deny("old attempt after retry check", w, work.Run, work.Attempt, hash, http.StatusNotFound, domain.Missing)
		deny("reserved replacement before claim", w, work.Run, next, hash, http.StatusNotFound, domain.Missing)
		claim(work.Run, next)
		state(work.Run, "retry_preparing")
		deny("claimed replacement before start", w, work.Run, next, hash, http.StatusNotFound, domain.Missing)
		if _, err := w.StartWork(ctx, work.Run, next, work.InputHash); err != nil {
			t.Fatal(err)
		}
		state(work.Run, "retry_running")
		return next
	}

	q, err := m.Dispatch(ctx, "k05-primary", selection)
	if err != nil || q.Run != 1 {
		t.Fatal(err, q)
	}
	other, err := m.Dispatch(ctx, "k05-control-run", selection)
	if err != nil || other.Run != 2 {
		t.Fatal(err, other)
	}
	old, unrelated := claim(q.Run, ""), claim(other.Run, "")
	deny("original attempt before start", w, q.Run, old.Attempt, hash, http.StatusNotFound, domain.Missing)
	prog, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	worker := exec.CommandContext(ctx, prog, "-test.run=^TestK05OriginalWorker$")
	worker.Env = []string{"BEAN_K05_ORIGINAL_WORKER=1", "BEAN_ADDR=" + f.addr, "BEAN_TOKEN=" + f.worker,
		"BEAN_K05_ATTEMPT=" + old.Attempt, "BEAN_K05_INPUT_HASH=" + old.InputHash, "BEAN_K05_NOTE_HASH=" + hash}
	out, err := worker.Output()
	var fromOriginal domain.KnowledgeRead
	if err != nil || json.NewDecoder(bytes.NewReader(out)).Decode(&fromOriginal) != nil || fromOriginal != (domain.KnowledgeRead{Run: q.Run, Attempt: old.Attempt, Hash: hash, Text: string(text)}) {
		t.Fatalf("original synthetic worker did not read the selected note and exit: %v", err)
	}
	state(q.Run, "running")
	read("original attempt before recorded loss", q.Run, old.Attempt)
	evidence := fmt.Sprintf("synthetic worker process %d exited without returning a result", worker.ProcessState.Pid())
	f.call(f.owner, "invalid_state", "retry-checked", "1", old.Attempt, old.InputHash, "--stopped", evidence)
	if _, err := w.StartWork(ctx, other.Run, unrelated.Attempt, unrelated.InputHash); err != nil {
		t.Fatal(err)
	}
	newPlan := draftNote(t, f, []byte("# 另一份获选前的候选笔记\n"))
	next := retry(old, evidence)
	deny("old attempt after replacement start", w, q.Run, old.Attempt, hash, http.StatusNotFound, domain.Missing)
	deny("wrong note digest", w, q.Run, next, newPlan.Spec.KnowledgeHash, http.StatusNotFound, domain.Missing)
	deny("other run's running attempt", w, q.Run, unrelated.Attempt, hash, http.StatusNotFound, domain.Missing)
	deny("replacement attempt with other run ID", w, other.Run, next, hash, http.StatusNotFound, domain.Missing)
	deny("main on worker knowledge endpoint", m, q.Run, next, hash, http.StatusForbidden, domain.Denied)
	read("started replacement in stored retry_running", q.Run, next)

	fix := bytes.Replace(old.Input, []byte("day > start && day <= next"), []byte("day >= start && day < next"), 1)
	if bytes.Equal(fix, old.Input) {
		t.Fatal("synthetic coding repair did not change the source")
	}
	sourceHash := domain.Hash(fix)
	if result, err := w.Report(ctx, q.Run, next, sourceHash, fix); err != nil || result.State != "applied" {
		t.Fatal("synthetic Go result was not applied", result, err)
	}
	state(q.Run, "retry_succeeded")
	deny("replacement after completion", w, q.Run, next, hash, http.StatusNotFound, domain.Missing)
	written, err := w.PublishCode(ctx, q.Run, next, sourceHash)
	if err != nil {
		t.Fatal(err)
	}
	open := func() []byte {
		t.Helper()
		cmd := exec.CommandContext(ctx, prog, "open", "1")
		cmd.Env = []string{"BEAN_TEST_CLI=1", "BEAN_ADDR=" + f.addr, "BEAN_TOKEN=" + f.main}
		b, err := cmd.Output()
		if err != nil || !bytes.Equal(b, fix) || domain.Hash(b) != written.Hash {
			t.Fatalf("original discussion did not open the written Go version: %v", err)
		}
		return b
	}
	opened := open()
	f.call(f.main, "artifact_mismatch", "accept", "1", domain.Hash(nil))
	f.call(f.main, "", "accept", "1", domain.Hash(opened))

	controlReplacement := retry(unrelated, "synthetic control worker stopped without returning a result")
	read("control replacement before approval supersession", other.Run, controlReplacement)
	f.call(f.owner, "", "approve", "2", newPlan.Digest)
	state(other.Run, "retry_running")
	deny("running control replacement with superseded approval", w, other.Run, controlReplacement, hash, http.StatusNotFound, domain.Missing)
	f.stop()
	f.start()
	m.Addr = f.addr
	open()
	var v domain.Inspection
	if err := m.Value(ctx, "GET", "/v1/threads/ledger/deliveries/1", nil, &v); err != nil || v.Thread != q.Thread || v.Run != q.Run || v.Issue != q.Issue || v.Revision != q.Revision || v.Attempt != next || v.AcceptedBy != "main" || v.IssueState != "accepted" || v.AcceptedHash != sourceHash || v.OutputHash != sourceHash || v.ActualPath != written.Path || !bytes.Equal(v.File, fix) || v.Spec.KnowledgeHash != hash || len(v.RetryChecks) != 1 || v.RetryChecks[0].Previous != old.Attempt || v.RetryChecks[0].Next != next || v.Tests == nil || v.Tests.Suite != coding.SuiteHash() || v.Tests.Before.Exit != 1 || v.Tests.After.Exit != 0 {
		t.Fatalf("original discussion lost the exact signed version after restart: %+v %v", v.Delivery, err)
	}
	var pinned domain.Plan
	if err := m.Value(ctx, "GET", "/v1/plans/ledger/revisions/1", nil, &pinned); err != nil || pinned.Active || pinned.Digest != selection.Digest || pinned.Spec.KnowledgeHash != hash || pinned.KnowledgeText != string(text) {
		t.Fatal("original approval receipt and note snapshot changed", err)
	}
	fileIs(t, f.root, written.Path, string(fix))
	fileIs(t, f.root, coding.Path, string(coding.Baseline))
	t.Logf("synthetic signature: thread=%s issue=%d run=%d attempt=%s file=%s source_sha256=%s approval_sha256=%s note_sha256=%s go_before=%d go_after=%d actor=%s", v.Thread, v.Issue, v.Run, v.Attempt, v.ActualPath, sourceHash, selection.Digest, hash, v.Tests.Before.Exit, v.Tests.After.Exit, v.AcceptedBy)
	if dir := os.Getenv("BEAN_K05_OUTPUT_DIR"); dir != "" {
		put(t, dir, v.ActualPath, string(v.File))
		put(t, dir, "knowledge.md", pinned.KnowledgeText)
		data, err := json.MarshalIndent(v, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		put(t, dir, "signed-inspection.json", string(data)+"\n")
	}
}
