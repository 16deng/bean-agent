//go:build linux || darwin

package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/16deng/bean-agent/internal/coding"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// A separate, controlled coding worker only writes to its private checkout.
func TestStoppedCodingFixture(t *testing.T) {
	mode := os.Getenv("BEAN_STOPPED_TEST_WORKER")
	if mode != "1" && mode != "incomplete" {
		t.Skip("child only")
	}
	src, err := os.ReadFile("range.go")
	if err != nil {
		t.Fatal(err)
	}
	replacement := "day >= start && day < next"
	if mode == "incomplete" {
		replacement = "day > start && day < next"
	}
	fix := bytes.Replace(src, []byte("day > start && day <= next"), []byte(replacement), 1)
	if !coding.Safe(fix) || bytes.Equal(src, fix) {
		t.Fatal("missing fixture repair")
	}
	if err = os.WriteFile("range.go", fix, 0600); err != nil {
		t.Fatal(err)
	}
}

func stoppedCodingFixture(t *testing.T, input []byte, mode string) (string, int, []byte) {
	t.Helper()
	dir := t.TempDir()
	put(t, dir, "range.go", string(input))
	prog, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	child := exec.CommandContext(t.Context(), prog, "-test.run=^TestStoppedCodingFixture$")
	child.Dir = dir
	child.Env = []string{"BEAN_STOPPED_TEST_WORKER=" + mode}
	if out, err := child.CombinedOutput(); err != nil {
		t.Fatalf("worker did not finish: %v %s", err, out)
	}
	old, err := os.ReadFile(filepath.Join(dir, "range.go"))
	if err != nil {
		t.Fatal(err)
	}
	return dir, child.ProcessState.Pid(), old
}

func TestOwnerChecksStoppedCodingAttempt(t *testing.T) {
	f := codingProject(t)
	_, job, c := claimCodingJob(t, f)
	args := []string{"retry-checked", "1", job.Attempt, job.InputHash, "--stopped", "unconfirmed"}
	f.call(f.owner, "invalid_state", args...)
	if _, err := c.StartWork(t.Context(), 1, job.Attempt, job.InputHash); err != nil {
		t.Fatal(err)
	}
	f.call(f.main, "", "lost", "1", job.Attempt)
	dir, pid, old := stoppedCodingFixture(t, job.Input, "1")
	args[5] = fmt.Sprintf("local worker %d exited; private source %s", pid, domain.Hash(old))
	f.call(f.main, "scope_denied", args...)
	f.call(f.worker, "scope_denied", args...)
	wrong := append([]string(nil), args...)
	wrong[3] = domain.Hash(nil)
	f.call(f.owner, "artifact_mismatch", wrong...)
	wrong = append([]string(nil), args...)
	wrong[5] = " "
	f.call(f.owner, "invalid_request", wrong...)
	put(t, f.root, coding.Path, "// user edit\n")
	f.call(f.owner, "preimage_changed", args...)
	fileIs(t, f.root, coding.Path, "// user edit\n")
	put(t, f.root, coding.Path, string(job.Input))
	for _, path := range []string{domain.CodingFile(1), "bean-candidates/run-1/" + coding.Path} {
		put(t, f.root, path, "// existing work\n")
		f.call(f.owner, "preimage_changed", args...)
		fileIs(t, f.root, path, "// existing work\n")
		if err := os.Remove(filepath.Join(f.root, path)); err != nil {
			t.Fatal(err)
		}
	}
	check := f.call(f.owner, "", args...)
	next, ok := check["next_attempt_id"].(string)
	if !ok || next == job.Attempt || !domain.ValidRequestKey(next) || check["checked_by"] != "owner" || check["stopped_evidence"] != args[5] {
		t.Fatal(check)
	}

	db, err := pgx.Connect(t.Context(), f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(t.Context())

	// Exercise the insert used by dispatchers built before retry reservations.
	_, err = db.Exec(t.Context(), `INSERT INTO bean_runs(revision,input_body,input_digest)
		SELECT revision,input_body,input_digest FROM bean_runs WHERE id=$1`, job.Run)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "55000" {
		t.Fatalf("reservation allowed another run from a legacy dispatcher: %v", err)
	}
	f.stop()
	f.start()
	if again := f.call(f.owner, "", args...); again["next_attempt_id"] != next || again["checked_at"] != check["checked_at"] {
		t.Fatal(again)
	}
	wrong = append([]string(nil), args...)
	wrong[5] = "different observation"
	f.call(f.owner, "idempotency_conflict", wrong...)
	v := f.call(f.main, "", "delivery", "1")
	h := v["retry_checks"].([]any)
	if v["run_state"] != "retry_ready" || v["attempt_id"] != next || len(h) != 1 || h[0].(map[string]any)["previous_attempt_id"] != job.Attempt || v["candidate_sha256"] != nil || v["actual_file"] != nil {
		t.Fatal(v)
	}
	fileIs(t, f.root, coding.Path, string(job.Input))
	fileIs(t, dir, "range.go", string(old))
}
