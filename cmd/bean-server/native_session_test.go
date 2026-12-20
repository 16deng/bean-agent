//go:build linux || darwin

package main

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
)

func TestNativeSessionReceipts(t *testing.T) {
	f := titleProject(t)
	const path = "/v1/threads/ledger/native-sessions"
	id := "native-" + domain.Hash([]byte(t.Name()))
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", "printf 'ready\\n'; IFS= read -r line; exit 23")
	cmd.Env = []string{}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	if marker, err := bufio.NewReader(stdout).ReadString('\n'); err != nil || marker != "ready\n" {
		t.Fatalf("child handshake: %q, %v", marker, err)
	}
	ready := domain.NativeObservation{Kind: "ready", CLI: "fixture", PID: cmd.Process.Pid}
	put := func(token, id string, o domain.NativeObservation) (domain.NativeSession, error) {
		var r domain.NativeSession
		err := (client.Client{Addr: f.addr, Token: token}).Value(ctx, "PUT", path+"/"+id, o, &r)
		return r, err
	}
	check := func(token, id string, o domain.NativeObservation, want error) domain.NativeSession {
		t.Helper()
		r, err := put(token, id, o)
		if err != want {
			t.Fatalf("%s: got %v, want %v", o.Kind, err, want)
		}
		return r
	}
	code := 23
	exit := ready
	exit.Kind, exit.ExitCode = "exit", &code
	check(f.owner, id, exit, domain.Missing)
	check(f.owner, "native-invalid", ready, domain.Invalid)
	check(f.main, id, ready, domain.Denied)
	check(f.worker, id, ready, domain.Denied)
	f.call(f.worker, string(domain.Denied), "native-sessions")
	if v := f.call(f.owner, "", "native-sessions"); v["thread_id"] != domain.Thread || !reflect.DeepEqual(v["sessions"], []any{}) {
		t.Fatal(v)
	}
	start := make(chan struct{})
	replies := make(chan domain.NativeSession, 8)
	for range cap(replies) {
		go func() {
			<-start
			r, err := put(f.owner, id, ready)
			if err != nil {
				t.Error(err)
			}
			replies <- r
		}()
	}
	close(start)
	first := <-replies
	for i := 1; i < cap(replies); i++ {
		if r := <-replies; !reflect.DeepEqual(first, r) {
			t.Errorf("ready replay differs: %+v", r)
		}
	}
	if first.LaunchID != id || first.PID != ready.PID || first.CLI != ready.CLI || first.ReadyAt.IsZero() || first.ExitedAt != nil || first.ExitCode != nil {
		t.Fatal(first)
	}
	if err := stdin.Close(); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err == nil || cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 23 {
		t.Fatalf("child wait: %v", err)
	}
	code = cmd.ProcessState.ExitCode()
	ended := check(f.owner, id, exit, nil)
	if ended.ExitCode == nil || *ended.ExitCode != code || ended.ExitedAt == nil || ended.ExitedAt.IsZero() || !ended.ReadyAt.Equal(first.ReadyAt) || ended.PID != ready.PID || ended.CLI != ready.CLI || ended.LaunchID != id {
		t.Fatal(ended)
	}
	wrong := ready
	wrong.PID++
	check(f.owner, id, wrong, domain.KeyConflict)
	wrong = ready
	wrong.CLI = "other"
	check(f.owner, id, wrong, domain.KeyConflict)
	badCode := 24
	wrong = exit
	wrong.ExitCode = &badCode
	check(f.owner, id, wrong, domain.KeyConflict)
	for _, o := range []domain.NativeObservation{ready, exit} {
		if r := check(f.owner, id, o, nil); !reflect.DeepEqual(ended, r) {
			t.Fatalf("exited replay differs: %+v", r)
		}
	}
	before := f.call(f.owner, "", "native-sessions")
	f.stop()
	f.start()
	after := f.call(f.main, "", "native-sessions")
	rows, ok := after["sessions"].([]any)
	if !reflect.DeepEqual(before, after) || !ok || len(rows) != 1 {
		t.Fatal(after)
	}
	row := rows[0].(map[string]any)
	if row["launch_id"] != id || row["pid"] != float64(ready.PID) || row["exit_code"] != float64(code) || row["exited_at"] == nil {
		t.Fatal(row)
	}
	// Fill the window with synthetic receipts for the fixture, not extra processes.
	var expected []domain.NativeSession
	expected = append(expected, ended)
	for i := range 51 {
		expected = append(expected, check(f.owner, fmt.Sprintf("native-%064x", i), ready, nil))
	}
	verifyNativeWindow(t, f, expected)
	for _, r := range expected[:50] {
		if r.LaunchID == id {
			t.Fatal("original receipt is still in the list window")
		}
	}
	if got := f.call(f.main, "", "native-sessions", id); !reflect.DeepEqual(got, row) {
		t.Fatalf("older receipt changed: got %v, want %v", got, row)
	}
	wrongID := "native-" + domain.Hash([]byte(t.Name()+"/unregistered"))
	f.call(f.main, string(domain.Missing), "native-sessions", wrongID)
	f.call(f.worker, string(domain.Denied), "native-sessions", id)
	prog, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"native-sessions", "native-invalid"}, {"native-sessions", id, "extra"}} {
		rejected := exec.CommandContext(ctx, prog, args...)
		rejected.Env = []string{"BEAN_TEST_CLI=1", "BEAN_ADDR=127.0.0.1:0", "BEAN_TOKEN=" + f.main}
		if out, err := rejected.CombinedOutput(); err == nil || !strings.Contains(string(out), string(domain.Invalid)) {
			t.Fatalf("invalid local lookup reached HTTP: %q (%v)", out, err)
		}
	}
	var result domain.NativeSession
	read := client.Client{Addr: f.addr, Token: f.main}
	if err := read.Value(t.Context(), "GET", path+"/native-invalid", nil, &result); err != domain.Invalid {
		t.Fatalf("malformed lookup: got %v, want %v", err, domain.Invalid)
	}
}

func verifyNativeWindow(t *testing.T, f *fixture, expected []domain.NativeSession) {
	t.Helper()
	sort.Slice(expected, func(i, j int) bool {
		if expected[i].ReadyAt.Equal(expected[j].ReadyAt) {
			return expected[i].LaunchID > expected[j].LaunchID
		}
		return expected[i].ReadyAt.After(expected[j].ReadyAt)
	})
	var result domain.NativeSessionList
	read := client.Client{Addr: f.addr, Token: f.owner}
	if err := read.Value(t.Context(), "GET", "/v1/threads/ledger/native-sessions", nil, &result); err != nil {
		t.Fatal(err)
	}
	if result.ThreadID != domain.Thread || !reflect.DeepEqual(result.Sessions, expected[:50]) {
		t.Fatalf("expected newest 50 sessions, got %d", len(result.Sessions))
	}
}
