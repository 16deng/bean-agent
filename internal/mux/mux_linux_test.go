//go:build linux

package mux

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/16deng/bean-agent/internal/project"
)

func TestNativeSessionsKeepControlCredentialsOutOfTheirEnvironment(t *testing.T) {
	controlKeys := []string{"BEAN_TOKEN", "BEAN_OWNER_TOKEN", "BEAN_MAIN_TOKEN", "BEAN_WORKER_TOKEN",
		"BEAN_EXECUTOR_TOKEN", "BEAN_DEVICE_TICKET", "BEAN_DATABASE_URL", "BEAN_TEST_DATABASE_URL"}
	for _, key := range controlKeys {
		t.Setenv(key, "synthetic-control-fixture")
	}
	for _, entry := range sessionEnv("worker", "fixture worker", "worker") {
		key, _, _ := strings.Cut(entry, "=")
		for _, controlKey := range controlKeys {
			if key == controlKey {
				t.Fatalf("native session inherited %s", key)
			}
		}
	}
}

func TestSessionPTYRunInputAndOSC7501(t *testing.T) {
	changed := make(chan struct{}, 32)
	s, err := StartSession("main", "main (sh)", "main", t.TempDir(), []string{"/bin/sh"}, 12, 60, func() {
		select {
		case changed <- struct{}{}:
		default:
		}
	})
	if err != nil {
		t.Fatalf("StartSession: %v", err)
	}
	defer s.Close()

	if err := s.WriteInput([]byte("printf '\\033]7501;state=done;summary=ready\\007READY_MARKER\\n'\n")); err != nil {
		t.Fatalf("WriteInput: %v", err)
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		snap := s.VT.Snapshot()
		joined := strings.Join(snap.Lines, "\n")
		st, sum := s.Status()
		if strings.Contains(joined, "READY_MARKER") && st == "done" && sum == "ready" {
			if err := s.Resize(20, 80); err != nil {
				t.Fatalf("Resize: %v", err)
			}
			return
		}
		select {
		case <-changed:
		case <-time.After(25 * time.Millisecond):
		}
	}
	st, sum := s.Status()
	t.Fatalf("timed out waiting for PTY output and OSC 7501 status; state=%q summary=%q screen=%q", st, sum, strings.Join(s.VT.Snapshot().Lines, "\n"))
}

func TestMuxTUISplitPaneInteractivePTY(t *testing.T) {
	head := strings.Repeat("a", 40)
	for _, tc := range []struct {
		name, binding, projectID, status string
	}{
		{"registered", `{"project_id":"fixture-project","name":"Fixture project","control_addr":"127.0.0.1:8389","initial_commit":"` + head + `"}`, "fixture-project", "read the control plan"},
		{"pending", `{"pending":{"control_addr":"127.0.0.1:8389","request":{"project_id":"fixture-project","name":"Fixture project","initial_commit":"` + head + `"}}}`, "", "project registration is pending"},
		{"damaged", `{`, "", "invalid Git project binding"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkMuxTerminalWithoutLocalDispatch(t, tc.binding, tc.projectID, tc.status)
		})
	}
}

func checkMuxTerminalWithoutLocalDispatch(t *testing.T, binding, projectID, status string) {
	t.Helper()
	repo := initTestGitRepo(t)
	if err := os.WriteFile(filepath.Join(repo, ".git", project.BindingFile), []byte(binding), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(muxSocketEnv, "stale-fixture-socket")
	t.Setenv("BEAN_PROJECT_ID", "stale-fixture-project")
	master, slave, err := openPTY(24, 100)
	if err != nil {
		t.Fatalf("openPTY: %v", err)
	}
	defer master.Close()
	defer slave.Close()

	done := make(chan error, 1)
	go func() {
		done <- Command([]string{"--foreground", "--dir", repo, "--main", "/bin/sh", "--worker", "api:/bin/sh"}, slave, slave, os.Stderr)
	}()

	outputCh := make(chan string, 1)
	go func() {
		var sb strings.Builder
		var buf [4096]byte
		for {
			n, err := master.Read(buf[:])
			if n > 0 {
				sb.Write(buf[:n])
			}
			if err != nil {
				outputCh <- sb.String()
				return
			}
		}
	}()

	// Wait briefly for TUI startup, type into main terminal, toggle sidebar, move to worker, and quit.
	time.Sleep(150 * time.Millisecond)
	_, _ = master.Write([]byte("printf 'MUX_MAIN_OK=%s:%s\\n' \"$BEAN_PROJECT_ID\" \"${BEAN_MUX_SOCKET-unset}\"\n"))
	time.Sleep(150 * time.Millisecond)
	_, _ = master.Write([]byte{0x02, 's'}) // prefix (Ctrl+B) + s -> sidebar
	time.Sleep(80 * time.Millisecond)
	_, _ = master.Write([]byte("j")) // select worker "api"
	time.Sleep(80 * time.Millisecond)
	_, _ = master.Write([]byte("\r")) // focus worker terminal
	time.Sleep(80 * time.Millisecond)
	_, _ = master.Write([]byte{0x11}) // Ctrl+Q arms quit confirmation
	time.Sleep(150 * time.Millisecond)
	select {
	case err := <-done:
		t.Fatalf("single Ctrl+Q must not quit foreground mux: %v", err)
	default:
	}
	_, _ = master.Write([]byte{0x11}) // second consecutive Ctrl+Q confirms quit

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("mux.Command returned error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for bean mux to quit on Ctrl+Q")
	}
	_ = slave.Close()
	_ = master.Close()
	screen := <-outputCh
	for _, want := range []string{"SESSIONS", "main (sh)", "api", "MUX_MAIN_OK=" + projectID + ":unset", status} {
		if !strings.Contains(screen, want) {
			t.Fatalf("expected %q in rendered TUI output", want)
		}
	}
}

func TestMuxCommandRejectsInvalidArgsAndNonTTY(t *testing.T) {
	var out, diag strings.Builder
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"unknown flag", []string{"--bogus"}, "unknown bean mux argument"},
		{"missing main value", []string{"--main"}, "--main requires a command"},
		{"missing worker value", []string{"--worker"}, "--worker requires NAME:COMMAND"},
		{"malformed worker", []string{"--worker", "onlyname"}, "NAME:COMMAND"},
		{"empty worker name", []string{"--worker", ":/bin/sh"}, "NAME:COMMAND"},
		{"name with foreground", []string{"--foreground", "--name", "demo"}, "--name cannot be combined with --foreground"},
		{"name with plan", []string{"--plan-revision", "1", "--name", "demo"}, "cannot be combined"},
		{"foreground with plan", []string{"--plan-revision", "1", "--foreground"}, "cannot be combined"},
		{"non-tty", nil, "interactive terminal"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := Command(tc.args, nil, &out, &diag)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Command(%v) err = %v, want substring %q", tc.args, err, tc.want)
			}
		})
	}
	if _, err := StartSession("bad", "bad", "worker", t.TempDir(), []string{"/nonexistent/bean-mux-cli"}, 10, 40, nil); err == nil {
		t.Fatal("StartSession accepted nonexistent executable")
	}
}
