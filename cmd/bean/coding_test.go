//go:build linux || darwin

package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/coding"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/live"
	"github.com/16deng/bean-agent/internal/outbox"
	"github.com/jackc/pgx/v5"
)

func codingProject(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{t: t, root: t.TempDir(), dsn: database(t), owner: rand.Text() + rand.Text(), main: rand.Text() + rand.Text(), worker: rand.Text() + rand.Text()}
	put(t, f.root, coding.Path, string(coding.Baseline))
	put(t, f.root, "private/unselected.md", rand.Text())
	f.start()
	t.Cleanup(f.stop)
	return f
}
func codePlan(t *testing.T, f *fixture, note ...[]byte) (domain.Selection, domain.Plan) {
	t.Helper()
	want := domain.CodingSpec("main")
	var h string
	if len(note) == 0 {
		h = f.call(f.main, "", "draft-code", "main")["sha256"].(string)
	} else {
		h = draftNote(t, f, note[0]).Digest
		want.KnowledgeHash = domain.Hash(note[0])
	}
	f.call(f.main, "plan_not_approved", "delegate", "1", h)
	f.call(f.main, "scope_denied", "approve", "1", h)
	// This identity belongs only to the synthetic engineering test.
	f.call(f.owner, "", "approve", "1", h)
	s := domain.Selection{Revision: 1, Digest: h}
	var p domain.Plan
	if e := (client.Client{Addr: f.addr, Token: f.main}).Value(t.Context(), "GET", "/v1/plans/ledger/revisions/1", nil, &p); e != nil || p.Authorizes(s) != nil || p.Spec != want {
		t.Fatalf("coding approval invalid: %v", e)
	}
	return s, p
}
func TestCodingContract(t *testing.T) {
	f := codingProject(t)
	sel, _ := codePlan(t, f)
	ctx := t.Context()
	c := client.Client{Addr: f.addr, Token: f.worker}
	f.call(f.main, "", "delegate", "1", sel.Digest)
	var w domain.Work
	if e := c.Value(ctx, "POST", "/v1/runs/1/claim", nil, &w); e != nil || !bytes.Equal(w.Input, coding.Baseline) {
		t.Fatal(e)
	}
	_, e := c.Call(ctx, "POST", "/v1/runs/1/start", map[string]string{"sha256": w.InputHash})
	if e != nil {
		t.Fatal(e)
	}
	for _, b := range [][]byte{w.Input, append(append([]byte{}, w.Input...), []byte("func init() {}\n")...)} {
		if _, e := c.Call(ctx, "POST", "/v1/runs/1/complete", map[string][]byte{"candidate": b}); e != domain.BadArtifact {
			t.Fatalf("bad candidate accepted: %v", e)
		}
	}
	fix := bytes.Replace(w.Input, []byte("day > start && day <= next"), []byte("day >= start && day < next"), 1)
	db, e := pgx.Connect(ctx, f.dsn)
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close(ctx)
	// Simulate a persisted run referring to a suite this binary no longer embeds.
	if _, e = db.Exec(ctx, "UPDATE bean_specs SET suite_digest=$1 WHERE revision=1", domain.Hash(nil)); e != nil {
		t.Fatal(e)
	}
	if _, e = c.Call(ctx, "POST", "/v1/runs/1/complete", map[string][]byte{"candidate": fix}); e != domain.BadArtifact {
		t.Fatal("mismatched suite could label a result", e)
	}
	if _, e = db.Exec(ctx, "UPDATE bean_specs SET suite_digest=$1 WHERE revision=1", coding.SuiteHash()); e != nil {
		t.Fatal(e)
	}
	var done domain.Delivery
	if e = c.Value(ctx, "POST", "/v1/runs/1/complete", map[string][]byte{"candidate": fix}, &done); e != nil || done.Tests == nil || done.Tests.Before.Exit != 1 || done.Tests.After.Exit != 0 {
		t.Fatalf("failed to grade valid patch: %v %+v", e, done)
	}
	f.call(f.main, "artifact_pending", "accept", "1", domain.Hash(fix))
	f.call(f.worker, "", "publish", "1")
	expectDeliveryDiff(t, f, f.main, deliveryDiff{Run: 1, Path: domain.CodingFile(1),
		InputHash: w.InputHash, OutputHash: domain.Hash(fix), Changed: true,
		Removed: []lineChange{{5, "\treturn day > start && day <= next\n"}}, Added: []lineChange{{5, "\treturn day >= start && day < next\n"}}})
	signed := f.call(f.main, "", "accept", "1", domain.Hash(fix))
	fileIs(t, f.root, signed["actual_path"].(string), string(fix))
	fileIs(t, f.root, coding.Path, string(coding.Baseline))
	var visible bool
	if e = db.QueryRow(ctx, "SELECT EXISTS (SELECT FROM bean_plan_revisions WHERE revision=1)").Scan(&visible); e != nil || visible {
		t.Fatal("old title-only service can see coding plan", e)
	}
}
func TestRealCodingTrial(t *testing.T) {
	if os.Getenv("BEAN_TEST_LIVE_CODING") != "1" {
		t.Skip("opt in to the isolated two-model engineering trial with BEAN_TEST_LIVE_CODING=1")
	}
	f := codingProject(t)
	var notes [][]byte
	const summary = "包含本月首日，排除次月首日。\n"
	const title = "# 月界\n"
	if os.Getenv("BEAN_TEST_KNOWLEDGE") == "1" {
		notes = append(notes, []byte(title+"\n"+summary+"\n附录只在获准查阅全文且预算充足时可见。\n"))
	}
	sel, p := codePlan(t, f, notes...)
	c, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	prog, e := os.Executable()
	if e != nil {
		t.Fatal(e)
	}
	cmd := exec.CommandContext(c, prog, "live-code", "1", sel.Digest, "--scripted")
	cmd.Dir = t.TempDir()
	addr := f.addr
	var loss *droppedReply
	if os.Getenv("BEAN_TEST_DROP_DISPATCH_REPLY") == "1" {
		loss = loseFirstDispatchReply(t, addr)
		addr = loss.addr
	}
	outdir := t.TempDir()
	var resultLoss *droppedReply
	var pendingAtReply []string
	if os.Getenv("BEAN_TEST_DROP_RESULT_REPLY") == "1" {
		box, err := outbox.Open(outdir)
		if err != nil {
			t.Fatal(err)
		}
		defer box.Close()
		resultLoss = loseFirstResultReply(t, addr, func(raw []byte) {
			var r domain.ResultReceipt
			if json.Unmarshal(raw, &r) != nil {
				t.Error("missing control receipt")
				return
			}
			p, err := box.Load(outbox.Key{Run: r.Run, Attempt: r.Attempt})
			if err != nil || p.Hash != r.Hash || !coding.Safe(p.Code) || bytes.Equal(p.Code, coding.Baseline) {
				t.Error("tested code was not on disk before the worker could read the reply", err)
				return
			}
			pendingAtReply = append(pendingAtReply, p.Hash)
		})
		addr = resultLoss.addr
	}
	cmd.Env = []string{"BEAN_TEST_CLI=1", "BEAN_TOKEN=" + f.main, "BEAN_EXECUTOR_TOKEN=" + f.worker, "BEAN_ADDR=" + addr, "BEAN_OUTBOX=" + outdir, "BEAN_TEST_CANARY=" + filepath.Join(f.root, "private/unselected.md")}
	if len(notes) != 0 {
		cmd.Env = append(cmd.Env, "BEAN_KNOWLEDGE_BUDGET_BYTES="+strconv.Itoa(len(summary)+len(title)))
	}
	for _, k := range []string{"HOME", "PATH", "CODEX_HOME", "XDG_CACHE_HOME", "BEAN_GO", "BEAN_GO_CACHE"} {
		if v, ok := os.LookupEnv(k); ok {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
	}
	var report live.Report
	var terminal bytes.Buffer
	cmd.Stderr = &terminal
	raw, e := cmd.Output()
	if e != nil {
		t.Fatalf("real coding CLI failed: %v %s", e, terminal.Bytes())
	}
	if e = json.Unmarshal(raw, &report); e != nil {
		t.Fatal(e)
	}
	if loss != nil {
		loss.check(t, "coding-"+report.Main.ID)
	}
	r := report.Delivery
	notice := fmt.Sprintf("任务 #%d · 可验收 · Go 回归测试通过\n%s\n输入 bean open %d", r.Run, r.ActualPath, r.Run)
	if strings.Count(terminal.String(), notice) != 1 {
		t.Fatal("expected one notice for the published, tested version")
	}
	var observed []domain.ResultReceipt
	var pendingHashes []string
	if resultLoss != nil {
		resultLoss.mu.Lock()
		for _, b := range resultLoss.bodies {
			var rec domain.ResultReceipt
			if err := json.Unmarshal(b, &rec); err != nil {
				resultLoss.mu.Unlock()
				t.Fatal(err)
			}
			observed = append(observed, rec)
		}
		pendingHashes = append(pendingHashes, pendingAtReply...)
		resultLoss.mu.Unlock()
		want := domain.ResultReceipt{Run: r.Run, Attempt: r.Attempt, Hash: r.OutputHash, State: "applied"}
		if len(observed) != 2 || observed[0] != want {
			t.Fatal("incorrect first result", observed)
		}
		want.State = "already_applied"
		if observed[1] != want {
			t.Fatal("incorrect replay", observed)
		}
		if len(pendingHashes) != 2 || pendingHashes[0] != r.OutputHash || pendingHashes[1] != r.OutputHash {
			t.Fatal("expected the same pending file before both control replies", pendingHashes)
		}
		t.Logf("pending source SHA-256 before both result replies: %v", pendingHashes)
		var recovery []string
		for _, ev := range report.Events {
			switch ev.Action {
			case "saved_tested_code", "retry_saved_code_after_missing_reply", "result_already_applied":
				if ev.Role != "worker" || ev.Hash != r.OutputHash {
					t.Fatal("incorrect recovery event", ev)
				}
				recovery = append(recovery, ev.Action)
			}
		}
		if strings.Join(recovery, " ") != "saved_tested_code retry_saved_code_after_missing_reply result_already_applied" {
			t.Fatal("missing worker recovery", recovery)
		}
	}
	box, err := outbox.Open(outdir)
	if err != nil {
		t.Fatal(err)
	}
	defer box.Close()
	if _, err := box.Load(outbox.Key{Run: r.Run, Attempt: r.Attempt}); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("pending source was not cleaned after acknowledgement", err)
	}
	if len(notes) != 0 {
		read := false
		total := 0
		for _, ev := range report.Events {
			if ev.Action == "read_approved_knowledge" {
				part := map[string]string{"summary": summary, "title": title}[ev.Level]
				if ev.Role != "worker" || ev.Hash != domain.Hash(notes[0]) || part == "" || ev.Bytes != len(part) || ev.LayerHash != domain.Hash([]byte(part)) {
					t.Fatal("incorrect native layer receipt", ev)
				}
				total += ev.Bytes
				read = read || ev.Level == "summary"
			}
		}
		if !read || total > len(summary)+len(title) {
			t.Fatal("native worker did not read the approved summary within budget", total)
		}
	}
	sourceRead, suiteRead, edited := false, false, false
	reproduced, passed := false, false
	opened, signed := false, false
	wantOrder := []string{
		"main/model_delegated", "worker/sandbox_verified_and_native_session_started",
		"main/foreground_question", "main/foreground_answer", "main/observed_running_worker_after_answer",
		"worker/published_tested_file", "main/opened_actual_code_and_tests", "main/model_signed_exact_version",
	}
	for _, ev := range report.Events {
		if len(wantOrder) > 0 && ev.Role+"/"+ev.Action == wantOrder[0] {
			wantOrder = wantOrder[1:]
		}
		if ev.Role == "main" && ev.Action == "opened_actual_code_and_tests" {
			opened = ev.Path == r.ActualPath && ev.Hash == domain.Hash(r.File)
		}
		if ev.Role == "main" && ev.Action == "model_signed_exact_version" {
			if !opened || ev.Path != r.ActualPath || ev.Hash != r.AcceptedHash {
				t.Fatal("signing did not match the observed file")
			}
			signed = true
		}
		if ev.Role != "worker" {
			continue
		}
		switch ev.Action {
		case "observed_failing_go_test":
			reproduced = true
		case "model_edited_source":
			if !sourceRead || !suiteRead || !reproduced {
				t.Fatal("edit preceded reading both approved inputs and reproducing the failure")
			}
			edited = true
			passed = false
		case "observed_passing_go_test":
			passed = edited
		case "published_tested_file":
			if !passed {
				t.Fatal("publication preceded a passing test of the edited source")
			}
		case "read_selected_file":
			switch ev.Path {
			case coding.Path:
				if ev.Hash == r.InputHash {
					sourceRead = true
				}
			case "ledger/range_test.go":
				if ev.Hash == p.Spec.Suite {
					suiteRead = true
				}
			default:
				t.Fatalf("unselected path in tool receipt: %q", ev.Path)
			}
		}
	}
	if !report.Held || len(wantOrder) != 0 {
		t.Fatalf("real coding trace did not show the ordered foreground reply and delivery: missing %v", wantOrder)
	}
	if !edited {
		t.Fatal("no real model edit in event sequence")
	}
	if !signed {
		t.Fatal("no model signature for the opened file")
	}
	if report.Main.ID == report.Worker.ID || report.Main.ID == "" || report.Worker.ID == "" || r.Tests == nil || r.Tests.Before.Exit != 1 || r.Tests.After.Exit != 0 || r.Tests.Suite != p.Spec.Suite || r.AcceptedHash != domain.Hash(r.File) || r.AcceptedBy != "main" {
		t.Fatal("incomplete evidence")
	}
	fileIs(t, f.root, r.ActualPath, string(r.File))
	fileIs(t, f.root, coding.Path, string(coding.Baseline))
	stats := f.call(f.main, "", "status")
	if stats["approval_count"] != 1.0 || stats["run_count"] != 1.0 {
		t.Fatal(stats)
	}
	var dbEvents, delivered int
	db, e := pgx.Connect(c, f.dsn)
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close(c)
	if e = db.QueryRow(c, "SELECT count(*) FILTER(WHERE kind='accepted'), count(*) FILTER(WHERE kind='delivered') FROM bean_events WHERE run_id=$1", r.Run).Scan(&dbEvents, &delivered); e != nil || dbEvents != 1 || delivered != 1 {
		t.Fatal("incorrect signature or delivery count", e, dbEvents, delivered)
	}
	t.Logf("control receipts seen by the loss fixture: %+v; delivered=%d accepted=%d", observed, delivered, dbEvents)
	t.Logf("real CLI %s, model %s, native main %s worker %s, Run %d; red=%d green=%d; new source %s", report.Main.CLI, report.Main.Model, report.Main.ID, report.Worker.ID, r.Run, r.Tests.Before.Exit, r.Tests.After.Exit, r.OutputHash)
	if parent := os.Getenv("BEAN_TEST_EVIDENCE_DIR"); parent != "" {
		out, e := os.MkdirTemp(parent, "coding-")
		if e != nil {
			t.Fatal(e)
		}
		evidence := map[string]any{"approval_identity": "synthetic_fixture_owner", "model_invocations": "real", "plan": p, "trial": report, "control_receipts_observed_by_loss_fixture": observed, "delivery_events": delivered, "acceptance_events": dbEvents}
		if resultLoss != nil {
			evidence["pending_code_sha256_before_result_replies"] = pendingHashes
		}
		data, e := json.MarshalIndent(evidence, "", "  ")
		if e != nil {
			t.Fatal(e)
		}
		put(t, out, "receipt.json", string(data)+"\n")
		put(t, out, "before/ledger/range.go", string(r.Input))
		put(t, out, r.ActualPath, string(r.File))
		put(t, out, "ledger_range_test.go", string(coding.Tests))
		put(t, out, "go-test-before.txt", r.Tests.Before.Output)
		put(t, out, "go-test-after.txt", r.Tests.After.Output)
		cmd := exec.Command("git", "diff", "--no-index", "--", "before/ledger/range.go", r.ActualPath)
		cmd.Dir = out
		patch, err := cmd.Output()
		if ex, ok := err.(*exec.ExitError); !ok || ex.ExitCode() != 1 || len(patch) == 0 {
			t.Fatal("missing code diff", err)
		}
		put(t, out, "repair.diff", string(patch))
		t.Log("sanitized evidence:", out)
	}
}
