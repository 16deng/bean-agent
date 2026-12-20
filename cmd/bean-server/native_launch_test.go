//go:build linux || darwin

package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"testing"
	"time"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
)

// Run with: sh scripts/test-postgres.sh go test -count=1 -run '^TestNativeLaunchPTY$' ./cmd/bean
// The authority response body is deliberately opaque: the supplied references
// do not specify its schema or the native-handshake diagnostic format.
func TestNativeLaunchPTY(t *testing.T) {
	f := titleProject(t)
	const path = "/v1/threads/ledger/native-sessions"
	const authority = path + "/observation-authority"
	owner := client.Client{Addr: f.addr, Token: f.owner}
	main := client.Client{Addr: f.addr, Token: f.main}
	for _, check := range []struct {
		c    client.Client
		want error
	}{
		{owner, nil},
		{main, domain.Denied},
		{client.Client{Addr: f.addr, Token: f.worker}, domain.Denied},
	} {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		var body json.RawMessage
		err := check.c.Value(ctx, "GET", authority, nil, &body)
		cancel()
		if err != check.want {
			t.Fatalf("observation authority: got %v, want %v", err, check.want)
		}
	}

	work := t.TempDir()
	bin := filepath.Join(work, "bean")
	goExe := os.Getenv("BEAN_GO")
	if goExe == "" {
		goExe = "go"
	}
	if out, err := exec.CommandContext(t.Context(), goExe, "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build bean: %v: %s", err, out)
	}

	list := func() []domain.NativeSession {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		var result domain.NativeSessionList
		if err := owner.Value(ctx, "GET", path, nil, &result); err != nil {
			t.Fatal(err)
		}
		if result.ThreadID != domain.Thread {
			t.Fatal("native sessions returned the wrong thread")
		}
		return result.Sessions
	}
	run := func(mode string) int {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "python3", "../../scripts/test-native-launch-pty.py", "--bean", bin, "--mode", mode)
		cmd.Env = []string{
			"PATH=" + os.Getenv("PATH"), "LC_ALL=C", "HOME=" + work,
			"BEAN_ADDR=" + f.addr, "BEAN_OWNER_TOKEN=" + f.owner, "BEAN_MAIN_TOKEN=" + f.main,
		}
		out, err := cmd.Output()
		if err != nil {
			// The harness emits only fixed diagnostics, not child output.
			if e, ok := err.(*exec.ExitError); ok {
				t.Fatalf("%s: %v: %s", mode, err, e.Stderr)
			}
			t.Fatalf("%s: %v", mode, err)
		}
		var receipt struct {
			PID int `json:"pid"`
		}
		if err := json.Unmarshal(out, &receipt); err != nil {
			t.Fatalf("%s: invalid harness receipt", mode)
		}
		return receipt.PID
	}

	if len(list()) != 0 {
		t.Fatal("fixture already has receipts")
	}
	for _, mode := range []string{"no-handshake", "wrong-role", "non-tty"} {
		run(mode)
		if len(list()) != 0 {
			t.Fatalf("%s unexpectedly created a receipt", mode)
		}
	}

	idPattern := regexp.MustCompile(`^native-[0-9a-f]{64}$`)
	seen := make(map[string]domain.NativeSession)
	for i, launch := range []struct {
		mode string
		code int
	}{
		{"handshake", 23},
		{"handshake", 23},
		{"early-exit", 17},
		{"ctrl-c", 130},
	} {
		pid := run(launch.mode)
		rows := list()
		if len(rows) != i+1 {
			t.Fatalf("launch %d (%s): got %d rows, want %d; duplicate handshakes must not create rows", i+1, launch.mode, len(rows), i+1)
		}
		var added []domain.NativeSession
		for _, row := range rows {
			if prior, ok := seen[row.LaunchID]; ok {
				if !reflect.DeepEqual(prior, row) {
					t.Fatal("relaunch changed an existing receipt")
				}
			} else {
				added = append(added, row)
			}
		}
		if len(added) != 1 {
			t.Fatal("expected exactly one fresh launch ID")
		}
		row := added[0]
		if pid <= 0 || row.PID != pid || row.CLI != "fixture" || !idPattern.MatchString(row.LaunchID) ||
			row.ReadyAt.IsZero() || row.ExitedAt == nil || row.ExitedAt.Before(row.ReadyAt) ||
			row.ExitCode == nil || *row.ExitCode != launch.code {
			t.Fatalf("%s: invalid launch receipt (want PID %d and exit %d): %+v", launch.mode, pid, launch.code, row)
		}
		seen[row.LaunchID] = row
		t.Logf("foreground fixture %s: observed PID %d, recorded exit %d", launch.mode, pid, launch.code)
	}

	f.stop()
	f.start()
	for id, want := range seen {
		ownerRow := f.call(f.owner, "", "native-sessions", id)
		mainRow := f.call(f.main, "", "native-sessions", id)
		if !reflect.DeepEqual(ownerRow, mainRow) {
			t.Fatal("owner and main exact lookups disagree")
		}
		b, err := json.Marshal(ownerRow)
		if err != nil {
			t.Fatal(err)
		}
		var got domain.NativeSession
		if err := json.Unmarshal(b, &got); err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("exact lookup for %s did not return the stored receipt", id)
		}
	}
}
