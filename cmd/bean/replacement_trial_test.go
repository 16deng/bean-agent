//go:build linux || darwin

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/coding"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/live"
	"github.com/jackc/pgx/v5"
)

func TestRealCodingReplacementTrial(t *testing.T) {
	if os.Getenv("BEAN_TEST_LIVE_REPLACEMENT") != "1" {
		t.Skip("opt in to a native replacement worker on the synthetic project")
	}
	f := codingProject(t)
	sel, old, worker := claimCodingJob(t, f)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	run := strconv.Itoa(old.Run)
	if _, err := worker.StartWork(ctx, old.Run, old.Attempt, old.InputHash); err != nil {
		t.Fatal(err)
	}
	_, pid, late := stoppedCodingFixture(t, old.Input, "incomplete")
	lateHash := domain.Hash(late)
	f.call(f.main, "", "lost", run, old.Attempt)
	m := client.Client{Addr: f.addr, Token: f.main}
	hold, err := m.InspectRun(ctx, old.Run)
	if err != nil || hold.RunState != "needs_check" || hold.Attempt != old.Attempt || hold.ActualPath != "" || len(hold.RetryChecks) != 0 {
		t.Fatalf("lost attempt was not held for checking: %+v %v", hold.Delivery, err)
	}
	f.call(f.main, "invalid_state", "delegate", strconv.Itoa(sel.Revision), sel.Digest, "--key", "replacement")
	if _, err := worker.Report(ctx, old.Run, old.Attempt, lateHash, late); err != domain.WrongState {
		t.Fatal("unchecked attempt could submit", err)
	}
	fileIs(t, f.root, coding.Path, string(old.Input))

	basis := fmt.Sprintf("fixed worker PID %d exited; observed private source SHA-256 %s", pid, lateHash)
	check := f.call(f.owner, "", "retry-checked", run, old.Attempt, old.InputHash, "--stopped", basis)
	next, ok := check["next_attempt_id"].(string)
	if !ok || next == old.Attempt || !domain.ValidRequestKey(next) {
		t.Fatal(check)
	}
	reserved, err := m.InspectRun(ctx, old.Run)
	if err != nil || reserved.RunState != "retry_ready" || reserved.Attempt != next || reserved.ActualPath != "" {
		t.Fatalf("checking should only reserve the replacement: %+v %v", reserved.Delivery, err)
	}

	prog, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, prog, "resume-code", run, next)
	cmd.Dir = t.TempDir()
	cmd.Env = []string{"BEAN_TEST_CLI=1", "BEAN_ADDR=" + f.addr, "BEAN_TOKEN=" + f.main,
		"BEAN_EXECUTOR_TOKEN=" + f.worker, "BEAN_OUTBOX=" + t.TempDir(), "BEAN_TEST_CANARY=" + filepath.Join(f.root, "private/unselected.md")}
	for _, key := range []string{"HOME", "PATH", "CODEX_HOME", "XDG_CACHE_HOME", "BEAN_GO", "BEAN_GO_CACHE"} {
		if val, ok := os.LookupEnv(key); ok {
			cmd.Env = append(cmd.Env, key+"="+val)
		}
	}
	raw, err := cmd.Output()
	if err != nil {
		if failure, ok := err.(*exec.ExitError); ok {
			t.Fatalf("resume-code failed: %v %s", err, failure.Stderr)
		}
		t.Fatal(err)
	}
	var resumed live.ResumeReport
	if err = json.Unmarshal(raw, &resumed); err != nil {
		t.Fatal(err)
	}
	d := resumed.Delivery
	if resumed.Worker.ID == "" || d.Thread != domain.Thread || d.Run != old.Run || d.Issue != hold.Issue || d.Revision != sel.Revision ||
		d.Attempt != next || d.InputHash != old.InputHash || d.IssueState != "awaiting_acceptance" ||
		d.AcceptedBy != "" || d.ActualPath != domain.CodingFile(old.Run) || d.OutputHash == lateHash ||
		d.Tests == nil || d.Tests.Before.Exit != 1 || d.Tests.After.Exit != 0 {
		t.Fatalf("native session did not deliver the reserved replacement: %+v", d)
	}

	if r, err := worker.Report(ctx, old.Run, old.Attempt, lateHash, late); err != domain.LateArchived || r.State != "" {
		t.Fatalf("late result gained a current receipt: %+v %v", r, err)
	}
	archived, err := m.ArchivedCode(ctx, old.Run, old.Attempt, lateHash)
	if err != nil || !bytes.Equal(archived, late) {
		t.Fatal("old workspace source did not reopen from its archive", err)
	}
	current, err := m.InspectRun(ctx, old.Run)
	if err != nil || current.Attempt != next || current.IssueState != d.IssueState || current.AcceptedBy != "" ||
		current.OutputHash != d.OutputHash || domain.Hash(current.File) != d.OutputHash ||
		len(current.RetryChecks) != 1 || current.RetryChecks[0].Previous != old.Attempt || current.RetryChecks[0].Next != next ||
		current.RetryChecks[0].By != "owner" || current.RetryChecks[0].Evidence != basis || current.RetryChecks[0].ArchivedHash != lateHash {
		t.Fatalf("late result changed the current delivery or check: %+v %+v %v", current.Delivery, current.RetryChecks, err)
	}
	fileIs(t, f.root, d.ActualPath, string(current.File))
	fileIs(t, f.root, coding.Path, string(old.Input))
	if status := f.call(f.main, "", "status"); status["run_count"] != 1.0 || status["approval_count"] != 1.0 {
		t.Fatal(status)
	}

	db, err := pgx.Connect(ctx, f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(ctx)
	var held, started, delivered int
	if err = db.QueryRow(ctx, "SELECT count(*) FILTER(WHERE kind='needs_check'), count(*) FILTER(WHERE kind='started'), count(*) FILTER(WHERE kind='delivered') FROM bean_events WHERE run_id=$1", old.Run).Scan(&held, &started, &delivered); err != nil || held != 1 || started != 2 || delivered != 1 {
		t.Fatal(held, started, delivered, err)
	}
	t.Logf("Run %s old=%s new=%s check=%q worker=%s archived=%s actual=%s holds=%d starts=%d deliveries=%d", run, old.Attempt, next, basis, resumed.Worker.ID, lateHash, d.OutputHash, held, started, delivered)
	if parent := os.Getenv("BEAN_TEST_EVIDENCE_DIR"); parent != "" {
		out, err := os.MkdirTemp(parent, "replacement-")
		if err != nil {
			t.Fatal(err)
		}
		evidence := map[string]any{"approval_identity": "synthetic_fixture_owner", "old_worker": "fixed_local_process", "old_pid": pid,
			"needs_check": hold.Delivery, "reservation": reserved.Delivery, "retry_check": current.RetryChecks[0], "new_worker": resumed,
			"needs_check_events": held, "started_events": started, "delivered_events": delivered}
		data, err := json.MarshalIndent(evidence, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		put(t, out, "receipt.json", string(data)+"\n")
		put(t, out, "original/"+coding.Path, string(old.Input))
		put(t, out, "archived/"+coding.Path, string(archived))
		put(t, out, d.ActualPath, string(current.File))
		put(t, out, "ledger_range_test.go", string(coding.Tests))
		t.Log("sanitized evidence:", out)
	}
}
