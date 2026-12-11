//go:build linux

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/16deng/bean-agent/internal/coding"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/live"
)

func TestRealCheckedRetryCoding(t *testing.T) {
	if os.Getenv("BEAN_TEST_LIVE_RETRY") != "1" {
		t.Skip("set BEAN_TEST_LIVE_RETRY=1 for one real Linux coding worker")
	}
	f := codingProject(t)
	_, old, worker := claimCodingJob(t, f)
	ctx := t.Context()
	if _, err := worker.StartWork(ctx, 1, old.Attempt, old.InputHash); err != nil {
		t.Fatal(err)
	}
	prog, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// This previous worker is a controlled child operating in its own checkout.
	dir := t.TempDir()
	put(t, dir, "range.go", string(old.Input))
	child := exec.CommandContext(ctx, prog, "-test.run=^TestPartialStoppedCodingFixture$")
	child.Dir, child.Env = dir, []string{"BEAN_STOPPED_TEST_WORKER=1"}
	if out, err := child.CombinedOutput(); err != nil {
		t.Fatalf("previous worker: %v %s", err, out)
	}
	previous, err := os.ReadFile(filepath.Join(dir, "range.go"))
	wantPartial := bytes.Replace(old.Input, []byte("day > start && day <= next"), []byte("day == start"), 1)
	if err != nil || !coding.Safe(previous) || bytes.Equal(previous, old.Input) || !bytes.Equal(previous, wantPartial) {
		t.Fatal("previous checkout", err)
	}
	f.call(f.main, "", "lost", "1", old.Attempt)
	evidence := fmt.Sprintf("local child %d exited; private source %s", child.ProcessState.Pid(), domain.Hash(previous))
	check := f.call(f.owner, "", "retry-checked", "1", old.Attempt, old.InputHash, "--stopped", evidence)
	next, ok := check["next_attempt_id"].(string)
	if !ok || !domain.ValidRequestKey(next) || next == old.Attempt || check["previous_attempt_id"] != old.Attempt || check["checked_by"] != "owner" {
		t.Fatal("synthetic owner did not reserve a distinct replacement attempt")
	}
	cmd := exec.CommandContext(ctx, prog, "resume-code", "1", next)
	cmd.Dir = t.TempDir()
	cmd.Env = []string{"BEAN_TEST_CLI=1", "BEAN_TOKEN=" + f.main, "BEAN_EXECUTOR_TOKEN=" + f.worker, "BEAN_ADDR=" + f.addr,
		"BEAN_OUTBOX=" + t.TempDir(), "BEAN_TEST_CANARY=" + filepath.Join(f.root, "private/unselected.md")}
	for _, k := range []string{"HOME", "PATH", "CODEX_HOME", "XDG_CACHE_HOME", "BEAN_GO", "BEAN_GO_CACHE"} {
		if v, ok := os.LookupEnv(k); ok {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
	}
	raw, err := cmd.Output()
	if err != nil {
		if exit, ok := err.(*exec.ExitError); ok {
			var fault struct{ Error string }
			if json.Unmarshal(raw, &fault) == nil && fault.Error != "" {
				t.Fatalf("resume-code exited %d (%s)", exit.ExitCode(), fault.Error)
			}
		}
		t.Fatalf("resume-code: %v", err)
	}
	var result live.ResumeReport
	if err = json.Unmarshal(raw, &result); err != nil {
		t.Fatal(err)
	}
	d := result.Delivery
	if result.Worker.ID == "" || result.Worker.Model == "" || result.Worker.CLI == "" ||
		d.Thread != "ledger" || d.Issue != old.Run || d.Run != old.Run || d.Attempt != next || d.InputHash != old.InputHash ||
		d.Tests == nil || d.Tests.Before.Exit != 1 || d.Tests.After.Exit != 0 || d.Tests.Suite != coding.SuiteHash() ||
		d.IssueState != "awaiting_acceptance" || d.RunState != "succeeded" || d.WriteState != "written" ||
		d.AcceptedHash != "" || d.AcceptedBy != "" {
		t.Fatal("native worker receipt lost the run, source, Go or acceptance binding")
	}
	b, err := os.ReadFile(filepath.Join(f.root, filepath.FromSlash(d.ActualPath)))
	if err != nil || domain.Hash(b) != d.OutputHash || !coding.Safe(b) {
		t.Fatal("actual source", err)
	}
	if _, err = worker.Report(ctx, 1, old.Attempt, domain.Hash(previous), previous); err != domain.LateArchived {
		t.Fatal("late result", err)
	}
	fileIs(t, f.root, d.ActualPath, string(b))
	fileIs(t, f.root, coding.Path, string(old.Input))
	if bytes.Equal(previous, b) || domain.Hash(previous) == d.OutputHash {
		t.Fatal("fixture did not distinguish the old partial work")
	}
	f.stop()
	f.start()
	for _, check := range []struct {
		args []string
		want []byte
	}{
		{[]string{"open-late", "1", old.Attempt, domain.Hash(previous)}, previous},
		{[]string{"open", "1"}, b},
	} {
		read := exec.CommandContext(ctx, prog, check.args...)
		read.Env = []string{"BEAN_TEST_CLI=1", "BEAN_ADDR=" + f.addr, "BEAN_TOKEN=" + f.main}
		got, err := read.Output()
		if err != nil || !bytes.Equal(got, check.want) {
			t.Fatalf("reopen %s after restart: %v", check.args[0], err)
		}
	}
	fileIs(t, f.root, d.ActualPath, string(b))
	fileIs(t, f.root, coding.Path, string(old.Input))
	current := f.call(f.main, "", "delivery", "1")
	if current["run_id"] != float64(d.Run) || current["attempt_id"] != next || current["candidate_sha256"] != d.OutputHash ||
		current["issue_state"] != "awaiting_acceptance" || current["accepted_sha256"] != nil || current["accepted_by"] != nil {
		t.Fatal("delivery identity or explicit acceptance state changed after restart")
	}
	status := f.call(f.main, "", "status")
	if status["run_count"] != 1.0 {
		t.Fatal("expected one Run after restart")
	}
	t.Logf("native %s with %s; one Run after restart; zero acceptances; old=%s current=%s",
		result.Worker.Model, result.Worker.CLI, domain.Hash(previous), domain.Hash(b))
	if parent := os.Getenv("BEAN_TEST_EVIDENCE_DIR"); parent != "" {
		data, err := json.MarshalIndent(map[string]any{
			"native_model": result.Worker.Model, "native_cli": result.Worker.CLI, "native_worker_session_observed": true,
			"controlled_old_process_stopped": true, "checked_by_synthetic_owner": true,
			"issue": d.Issue, "run": d.Run, "thread": d.Thread, "run_count": status["run_count"],
			"initial_sha256": domain.Hash(old.Input), "late_sha256": domain.Hash(previous), "current_sha256": domain.Hash(b),
			"late_bytes": len(previous), "current_bytes": len(b), "late_report_status": string(domain.LateArchived),
			"go_before": d.Tests.Before.Exit, "go_after": d.Tests.After.Exit, "go_suite_sha256": d.Tests.Suite,
			"issue_state_after_restart": current["issue_state"], "accepted_after_restart": false,
			"open_late_matches_after_restart": true, "open_current_matches_after_restart": true,
			"original_and_written_files_intact_after_restart": true,
		}, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		put(t, parent, "observations.json", string(data)+"\n")
		put(t, parent, "previous.go", string(previous))
		put(t, parent, "current.go", string(b))
	}
}

// This child makes a safe partial edit which cannot pass the Go month tests.
func TestPartialStoppedCodingFixture(t *testing.T) {
	if os.Getenv("BEAN_STOPPED_TEST_WORKER") != "1" {
		t.Skip("controlled child only")
	}
	src, err := os.ReadFile("range.go")
	if err != nil {
		t.Fatal(err)
	}
	edit := bytes.Replace(src, []byte("day > start && day <= next"), []byte("day == start"), 1)
	if bytes.Equal(edit, src) || !coding.Safe(edit) {
		t.Fatal("unexpected partial fixture")
	}
	if err := os.WriteFile("range.go", edit, 0600); err != nil {
		t.Fatal(err)
	}
}
