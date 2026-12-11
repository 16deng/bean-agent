//go:build linux

package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestManagedTerminalPTY(t *testing.T) {
	work := t.TempDir()
	root := filepath.Join(work, "project")
	bound := filepath.Join(work, "original-project")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	const preserved = "original project bytes\n"
	if err := os.WriteFile(filepath.Join(root, "preserve"), []byte(preserved), 0600); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(work, "bean")
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	goTool := os.Getenv("BEAN_GO")
	if goTool == "" {
		goTool = "go"
	}
	if out, err := exec.CommandContext(ctx, goTool, "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build bean: %v: %s", err, out)
	}
	program := filepath.Join(work, "stateful-program")
	const fixtureProgram = `#!/bin/sh
set -eu
test -t 0 && test -t 1 && test -t 2
test -z "${BEAN_TOKEN+x}${BEAN_OWNER_TOKEN+x}${BEAN_MAIN_TOKEN+x}${BEAN_WORKER_TOKEN+x}"
test -z "${BEAN_DATABASE_URL+x}${OPENAI_API_KEY+x}"
IFS= read -r original < ./preserve
test "$original" = 'original project bytes'
printf '%s\n' "$$" >> ./launches
value=cold
printf 'CHILD %s READY\n' "$$"
while IFS= read -r line; do
    case "$line" in
        heat) value=warm ;;
        change) value=hot ;;
        report) printf 'STATE %s %s\n' "$$" "$value" ;;
        finish) printf 'GOODBYE %s %s\n' "$$" "$value"; exit 23 ;;
    esac
done
`
	if err := os.WriteFile(program, []byte(fixtureProgram), 0700); err != nil {
		t.Fatal(err)
	}
	socket := "@bean-test-" + rand.Text()
	managed := []string{"BEAN_TERMINAL_SOCKET=" + socket, "BEAN_TERMINAL_PROGRAM=" + program, "OPENAI_API_KEY=synthetic-environment-sentinel"}

	// An unbound service cannot offer this terminal or run the fixed program.
	unbound := exec.CommandContext(ctx, bin, "serve")
	unbound.Env = append([]string{
		"BEAN_ADDR=127.0.0.1:0", "BEAN_DATABASE_URL=" + database(t),
		"BEAN_OWNER_TOKEN=" + rand.Text() + rand.Text(), "BEAN_MAIN_TOKEN=" + rand.Text() + rand.Text(),
	}, managed...)
	if out, err := unbound.CombinedOutput(); err == nil || !strings.Contains(string(out), "set BEAN_PROJECT_ROOT") {
		t.Fatalf("unbound service: %v: %s", err, out)
	}

	f := &fixture{t: t, root: root, dsn: database(t), owner: rand.Text() + rand.Text(), main: rand.Text() + rand.Text(), worker: rand.Text() + rand.Text()}
	f.start(managed...)
	t.Cleanup(f.stop)
	// Opening the child in the bound inode must keep working when the original
	// name has been replaced. The replacement must receive no output.
	if err := os.Rename(root, bound); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "preserve"), []byte("replacement\n"), 0600); err != nil {
		t.Fatal(err)
	}
	probe := exec.CommandContext(ctx, "python3", "../../scripts/test-managed-terminal-pty.py", "--bean", bin, "--bound", bound)
	probe.Env = []string{
		"PATH=" + os.Getenv("PATH"), "LC_ALL=C", "TERM=xterm", "BEAN_TERMINAL_SOCKET=" + socket,
		"BEAN_OWNER_TOKEN=" + f.owner, "BEAN_MAIN_TOKEN=" + f.main, "BEAN_WORKER_TOKEN=" + f.worker,
	}
	log, err := probe.Output()
	if err != nil {
		if exit, ok := err.(*exec.ExitError); ok {
			t.Fatalf("managed PTY: %v: %s", err, exit.Stderr)
		}
		t.Fatal(err)
	}
	var report struct {
		OriginalPID int `json:"original_pid"`
		CleanupPID  int `json:"cleanup_pid"`
	}
	if err := json.Unmarshal(log, &report); err != nil || report.OriginalPID <= 0 || report.CleanupPID <= 0 || report.OriginalPID == report.CleanupPID {
		t.Fatalf("invalid managed PTY report: %s", log)
	}
	if err := f.server.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if err := f.server.Wait(); err != nil {
		t.Fatal(err)
	}
	f.server = nil
	for _, pid := range []int{report.OriginalPID, report.CleanupPID} {
		if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
			t.Fatalf("managed terminal child %d must be reaped: %v", pid, err)
		}
	}
	for path, want := range map[string]string{root: "replacement\n", bound: preserved} {
		got, err := os.ReadFile(filepath.Join(path, "preserve"))
		if err != nil || string(got) != want {
			t.Fatalf("project file changed: %s: %v", path, err)
		}
	}
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 1 {
		t.Fatalf("replacement project received file output: %v", err)
	}
	launches, err := os.ReadFile(filepath.Join(bound, "launches"))
	want := strconv.Itoa(report.OriginalPID) + "\n" + strconv.Itoa(report.CleanupPID) + "\n"
	if err != nil || string(launches) != want {
		t.Fatalf("unexpected launches %q: %v", launches, err)
	}
	t.Logf("%s; both child processes reaped and original files preserved", strings.TrimSpace(string(log)))
}
