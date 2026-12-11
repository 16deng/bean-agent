//go:build linux || darwin

package main

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/coding"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

func TestKnowledgeSurvivesMainHandoff(t *testing.T) {
	if os.Getenv("BEAN_TEST_DATABASE_URL") == "" {
		t.Fatal("run with scripts/test-postgres.sh")
	}
	const title = "# 月界\r\n"
	const summary = "本月首日计入。\r\n次月首日排除。\r\n"
	const full = "\r\n" + title + "\r\n" + summary + "\r\nextra details stay in the full layer\n"
	const nextName = "handoff-main"
	const beforeExpression = "day > start && day <= next"
	const fixedExpression = "day >= start && day < next"

	f := codingProject(t)
	ctx := t.Context()
	db, err := pgx.Connect(ctx, f.dsn)
	if err != nil {
		t.Fatal("PostgreSQL connection:", err)
	}
	defer db.Close(ctx)
	var pgVersion string
	var unixSocket bool
	if err := db.QueryRow(ctx, "SELECT current_setting('server_version'), inet_server_addr() IS NULL").Scan(&pgVersion, &unixSocket); err != nil {
		t.Fatal("PostgreSQL identity:", err)
	}
	t.Logf("PostgreSQL %s; Unix socket=%t; deterministic synthetic repair, no model", pgVersion, unixSocket)

	sel, approved := codePlan(t, f, []byte(full))
	if approved.ApprovedBy == nil || *approved.ApprovedBy != "owner" || approved.ApprovedAt == nil || approved.KnowledgeText != full {
		t.Fatal("initial approval does not bind the synthetic owner's exact knowledge")
	}
	old := client.Client{Addr: f.addr, Token: f.main}
	worker := client.Client{Addr: f.addr, Token: f.worker}
	queued, err := old.Dispatch(ctx, "ba08-original", sel)
	if err != nil || queued.Thread != domain.Thread || queued.Run < 1 || queued.Issue < 1 || queued.Revision != sel.Revision || queued.InputHash != domain.Hash(coding.Baseline) {
		t.Fatalf("dispatch the approved fixture: %+v, %v", queued, err)
	}
	run := strconv.Itoa(queued.Run)
	revision := strconv.Itoa(sel.Revision)
	runPath := "/v1/runs/" + run
	var job domain.Work
	if err := worker.Value(ctx, http.MethodPost, runPath+"/claim", nil, &job); err != nil || job.Run != queued.Run || !domain.ValidRequestKey(job.Attempt) || job.Spec != approved.Spec || job.InputHash != queued.InputHash || !bytes.Equal(job.Input, coding.Baseline) {
		t.Fatalf("claim original coding Run: %v", err)
	}
	var started domain.Delivery
	if err := worker.Value(ctx, http.MethodPost, runPath+"/start", map[string]string{"sha256": job.InputHash}, &started); err != nil || started.Run != queued.Run || started.Issue != queued.Issue || started.Attempt != job.Attempt || started.RunState != "running" {
		t.Fatalf("start original attempt: %+v, %v", started, err)
	}
	knowledgeHash := domain.Hash([]byte(full))
	wantSummary := domain.KnowledgeLayer{
		KnowledgeRead: domain.KnowledgeRead{Run: queued.Run, Attempt: job.Attempt, Hash: knowledgeHash, Text: summary},
		Level:         "summary",
		LayerHash:     domain.Hash([]byte(summary)),
		Bytes:         len(summary),
	}
	readSummary := func(stage string) domain.KnowledgeLayer {
		t.Helper()
		got, err := worker.KnowledgeLayer(ctx, queued.Run, job.Attempt, knowledgeHash, "summary", len(summary))
		if err != nil || got != wantSummary {
			t.Fatalf("%s: exact approved summary did not survive on the original attempt: %+v, %v", stage, got, err)
		}
		return got
	}
	beforeHandoff := readSummary("before handoff")
	t.Logf("started thread=%s issue=%d run=%d attempt=%s plan=%s knowledge=%s summary=%s bytes=%d", queued.Thread, queued.Issue, queued.Run, job.Attempt, sel.Digest, knowledgeHash, beforeHandoff.LayerHash, beforeHandoff.Bytes)

	initial := f.call(f.main, "", "main")
	if initial["thread_id"] != queued.Thread || initial["name"] != "main" || initial["epoch"] != 1.0 {
		t.Fatal("unexpected bootstrap main:", initial)
	}
	nextToken := rand.Text() + rand.Text()
	change := ba08CLI(t, f, f.owner, nextToken+"\n", "handoff", "1", nextName)
	if bytes.Contains(change, []byte(nextToken)) || bytes.Contains(change, []byte(domain.Hash([]byte(nextToken)))) {
		t.Fatal("handoff response disclosed a fixture credential")
	}
	var handed domain.Coordinator
	if err := json.Unmarshal(change, &handed); err != nil || handed != (domain.Coordinator{Thread: queued.Thread, Name: nextName, Epoch: 2}) {
		t.Fatalf("owner handoff: %+v, %v", handed, err)
	}
	f.call(f.main, "unauthenticated", "delegate", revision, sel.Digest, "--key", "ba08-retired-fresh")
	selected := client.Client{Addr: f.addr, Token: nextToken}
	checkPlan := func() {
		t.Helper()
		var plan domain.Plan
		if err := selected.Value(ctx, http.MethodGet, "/v1/plans/ledger/revisions/"+revision, nil, &plan); err != nil || !reflect.DeepEqual(plan, approved) || plan.Authorizes(sel) != nil {
			t.Fatalf("current main did not recover the original approval: %v", err)
		}
	}
	checkPlan()
	afterHandoff := readSummary("after handoff")
	if short, err := worker.KnowledgeLayer(ctx, queued.Run, job.Attempt, knowledgeHash, "summary", len(summary)-1); err != domain.KnowledgeBudget || short != (domain.KnowledgeLayer{}) {
		t.Fatalf("post-handoff budget did not reject the whole summary: %v", err)
	}
	if wrong, err := worker.KnowledgeLayer(ctx, queued.Run, "other-attempt", knowledgeHash, "summary", len(summary)); err != domain.Missing || wrong != (domain.KnowledgeLayer{}) {
		t.Fatalf("post-handoff knowledge leaked outside the original attempt: %v", err)
	}
	t.Logf("owner handoff to %s epoch=%d; retired fresh dispatch denied; same summary receipt; budget and attempt limits enforced", handed.Name, handed.Epoch)

	// Apply the approved fixture's fixed expression edit without a model.
	if bytes.Count(job.Input, []byte(beforeExpression)) != 1 {
		t.Fatal("expected one faulty expression in the approved fixture")
	}
	fixed := bytes.Replace(job.Input, []byte(beforeExpression), []byte(fixedExpression), 1)
	hash := domain.Hash(fixed)
	result, err := worker.Report(ctx, queued.Run, job.Attempt, hash, fixed)
	if err != nil || result != (domain.ResultReceipt{Run: queued.Run, Attempt: job.Attempt, Hash: hash, State: "applied"}) {
		t.Fatalf("report and grade fixed expression: %+v, %v", result, err)
	}
	path := "bean-deliveries/run-" + run + "/ledger/range.go"
	written, err := worker.PublishCode(ctx, queued.Run, job.Attempt, hash)
	if err != nil || written != (domain.WriteReceipt{Run: queued.Run, Attempt: job.Attempt, Hash: hash, Path: path}) {
		t.Fatalf("publish fixed expression on the original Run: %+v, %v", written, err)
	}
	inspect := func() domain.Inspection {
		t.Helper()
		var got domain.Inspection
		if err := selected.Value(ctx, http.MethodGet, "/v1/threads/ledger/deliveries/"+run, nil, &got); err != nil {
			t.Fatal("inspection in the original discussion:", err)
		}
		if got.Thread != queued.Thread || got.Run != queued.Run || got.Issue != queued.Issue || got.Attempt != job.Attempt || got.Revision != sel.Revision || got.Spec != approved.Spec || got.RunState != "succeeded" || got.WriteState != "written" || got.ActualPath != path || got.InputHash != queued.InputHash || got.OutputHash != hash || !bytes.Equal(got.Input, job.Input) || !bytes.Equal(got.Candidate, fixed) || !bytes.Equal(got.File, fixed) {
			t.Fatalf("inspection moved or changed the approved delivery: %+v", got.Delivery)
		}
		return got
	}
	pending := inspect()
	if pending.IssueState != "awaiting_acceptance" || pending.AcceptedHash != "" || pending.AcceptedBy != "" || pending.Tests == nil {
		t.Fatal("expected an unsigned and graded writeback")
	}
	grade := pending.Tests
	if grade.Suite != approved.Spec.Suite || grade.Before.Exit != 1 || grade.After.Exit != 0 ||
		!strings.Contains(grade.Before.Output, "--- FAIL: TestInMonth") ||
		!strings.Contains(grade.After.Output, "--- PASS: TestInMonth") ||
		!strings.Contains(grade.After.Output, "--- PASS: TestRangeProperties") {
		t.Fatalf("the approved Go suite did not show the expected failure and pass: %+v", grade)
	}
	fileIs(t, f.root, path, string(fixed))
	fileIs(t, f.root, coding.Path, string(job.Input))
	f.call(f.main, "unauthenticated", "accept", run, hash)
	opened := ba08CLI(t, f, nextToken, "", "open", run)
	if !bytes.Equal(opened, fixed) || domain.Hash(opened) != written.Hash {
		t.Fatal("current main opened different bytes than those written by the worker")
	}
	ready := inspect()
	if ready.IssueState != "awaiting_acceptance" || ready.AcceptedBy != "" || ready.AcceptedHash != "" {
		t.Fatal("delivery changed before the current main's explicit acceptance")
	}
	signed := f.call(nextToken, "", "accept", run, domain.Hash(opened))
	if signed["issue_id"] != float64(queued.Issue) || signed["issue_state"] != "accepted" || signed["accepted_by"] != "main" || signed["accepted_sha256"] != hash || signed["attempt_id"] != job.Attempt || signed["actual_path"] != path {
		t.Fatal("current main did not sign the exact opened version:", signed)
	}
	t.Logf("retired accept denied; current main opened and signed %s (%d bytes %s); Go exits %d -> %d suite=%s", path, len(opened), hash, grade.Before.Exit, grade.After.Exit, grade.Suite)

	f.stop()
	f.start()
	selected.Addr, worker.Addr = f.addr, f.addr
	var reopened domain.Coordinator
	if err := selected.Value(ctx, http.MethodGet, "/v1/threads/ledger/main", nil, &reopened); err != nil || reopened != handed {
		t.Fatalf("restarted control service lost the current main: %+v, %v", reopened, err)
	}
	f.call(f.main, "unauthenticated", "accept", run, hash)
	checkPlan()
	var inbox struct {
		Thread string `json:"thread_id"`
		Runs   []int  `json:"run_ids"`
	}
	if err := selected.Value(ctx, http.MethodGet, "/v1/threads/ledger/deliveries", nil, &inbox); err != nil || inbox.Thread != queued.Thread || !reflect.DeepEqual(inbox.Runs, []int{queued.Run}) {
		t.Fatalf("restarted discussion does not have exactly the original Run: %+v, %v", inbox, err)
	}
	reopenedDelivery := inspect()
	if reopenedDelivery.IssueState != "accepted" || reopenedDelivery.AcceptedHash != hash || reopenedDelivery.AcceptedBy != "main" || !reflect.DeepEqual(reopenedDelivery.Tests, grade) || !bytes.Equal(ba08CLI(t, f, nextToken, "", "open", run), opened) {
		t.Fatal("restarted control service could not reopen the exact signed version")
	}
	replay, err := worker.Report(ctx, queued.Run, job.Attempt, hash, fixed)
	if err != nil || replay != (domain.ResultReceipt{Run: queued.Run, Attempt: job.Attempt, Hash: hash, State: "already_applied"}) {
		t.Fatalf("replay after restart did not return the original result: %+v, %v", replay, err)
	}
	fileIs(t, f.root, path, string(opened))
	fileIs(t, f.root, coding.Path, string(job.Input))

	var runs, issues int
	if err := db.QueryRow(ctx, "SELECT (SELECT count(*) FROM bean_runs), (SELECT count(*) FROM bean_issues)").Scan(&runs, &issues); err != nil || runs != 1 || issues != 1 {
		t.Fatalf("persisted Run/Issue counts: %d/%d, %v", runs, issues, err)
	}
	type event struct {
		Kind     string `json:"kind"`
		Actor    string `json:"actor"`
		Run      int    `json:"run_id,omitempty"`
		Revision int    `json:"revision,omitempty"`
		Detail   string `json:"detail,omitempty"`
	}
	rows, err := db.Query(ctx, "SELECT kind, actor, COALESCE(run_id,0), COALESCE(revision,0), detail FROM bean_events ORDER BY id")
	if err != nil {
		t.Fatal("query persisted timeline:", err)
	}
	events, err := pgx.CollectRows(rows, pgx.RowToStructByPos[event])
	wantEvents := []event{
		{Kind: "drafted", Actor: "main", Revision: sel.Revision},
		{Kind: "approved", Actor: "owner", Revision: sel.Revision},
		{Kind: "queued", Actor: "main", Run: queued.Run, Revision: sel.Revision},
		{Kind: "started", Actor: "worker", Run: queued.Run, Revision: sel.Revision},
		{Kind: "main_changed", Actor: "owner", Detail: "epoch=2 name=" + nextName},
		{Kind: "delivered", Actor: "worker", Run: queued.Run, Revision: sel.Revision},
		{Kind: "accepted", Actor: "main", Run: queued.Run, Revision: sel.Revision},
	}
	if err != nil || !reflect.DeepEqual(events, wantEvents) {
		t.Fatalf("unexpected persisted timeline: %+v, %v", events, err)
	}
	t.Logf("after restart: Run=%d Issue=%d epoch=%d; replay=%s; Run/Issue rows=%d/%d; approvals=1 handoffs=1 deliveries=1 signoffs=1", queued.Run, queued.Issue, reopened.Epoch, replay.State, runs, issues)

	if out := os.Getenv("BEAN_BA08_EVIDENCE_DIR"); out != "" {
		record, err := json.MarshalIndent(map[string]any{
			"fixture": "deterministic expression replacement; zero model calls", "postgres_version": pgVersion,
			"postgres_unix_socket": unixSocket, "approval": approved, "queued": queued, "started": started,
			"summary_before": beforeHandoff, "summary_after": afterHandoff, "handoff": handed,
			"retired_dispatch": "unauthenticated", "retired_accept": "unauthenticated",
			"result": result, "writeback": written, "before_explicit_accept": ready.Delivery,
			"restarted_delivery":      reopenedDelivery.Delivery,
			"restarted_result_replay": replay, "run_rows": runs, "issue_rows": issues, "events": events,
		}, "", "  ")
		if err != nil {
			t.Fatal("marshal sanitized test evidence:", err)
		}
		put(t, out, "receipt.json", string(record)+"\n")
		put(t, out, "original-range.go", string(job.Input))
		put(t, out, "opened-range.go", string(opened))
		put(t, out, "go-test-before.txt", grade.Before.Output)
		put(t, out, "go-test-after.txt", grade.After.Output)
	}
}

func ba08CLI(t *testing.T, f *fixture, token, stdin string, args ...string) []byte {
	t.Helper()
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), program, args...)
	cmd.Dir = f.root
	cmd.Env = []string{"BEAN_TEST_CLI=1", "BEAN_ADDR=" + f.addr, "BEAN_TOKEN=" + token}
	cmd.Stdin = strings.NewReader(stdin)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%s CLI failed: %v", args[0], err)
	}
	return out
}
