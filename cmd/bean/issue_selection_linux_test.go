//go:build linux

package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"sync/atomic"
	"testing"
)

func TestIssueSelectionCLI(t *testing.T) {
	prog, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var reads atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reads.Add(1)
		if r.Method != http.MethodGet || r.RequestURI != "/v1/threads/ledger/deliveries/1" || r.Header.Get("Authorization") != "Bearer fixture" {
			t.Error("expected the authenticated delivery read for run 1")
		}
		http.Error(w, `{"error":"scope_denied"}`, http.StatusForbidden)
	}))
	defer srv.Close()

	check := func(name string, args []string, want string, wantReads int32) {
		t.Run(args[0]+"/"+name, func(t *testing.T) {
			before := reads.Load()
			cmd := exec.CommandContext(t.Context(), prog, args...)
			cmd.Dir = t.TempDir()
			cmd.Env = []string{"BEAN_TEST_CLI=1", "BEAN_ADDR=" + srv.Listener.Addr().String(), "BEAN_TOKEN=fixture"}
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			out, err := cmd.Output()
			exit, ok := err.(*exec.ExitError)
			if !ok || exit.ExitCode() != 1 || len(out) != 0 || stderr.String() != want+"\n" {
				t.Fatalf("want exit 1, empty stdout and %q on stderr, got %v, %d stdout bytes and %q", want, err, len(out), stderr.String())
			}
			if got := reads.Load() - before; got != wantReads {
				t.Fatalf("got %d delivery reads, want %d", got, wantReads)
			}
		})
	}

	const invalid = "invalid_request"
	for _, command := range []string{"export", "rehearse"} {
		args := []string{command, "+01", "2147483647", "attempt-1", "02", expectedHash, "out"}
		if command == "rehearse" {
			args = append(args, "commit", "parent")
		}
		check("valid selection", args, "scope_denied", 1)
		check("short", args[:len(args)-1], invalid, 0)
		check("extra", append(args, "extra"), invalid, 0)
		reject := func(field string, index int, value, exportError string) {
			bad := append([]string(nil), args...)
			bad[index] = value
			want := invalid
			if command == "export" {
				want = exportError
			}
			check(field, bad, want, 0)
		}
		reject("run", 1, "0", "run_id: invalid_request")
		reject("issue", 2, "2147483648", "issue_id: invalid_request")
		reject("attempt", 3, "", invalid)
		reject("revision", 4, "bad", "revision: invalid_request")
		reject("digest", 5, "bad", invalid)
	}
	check("first invalid number", []string{"export", "0", "0", "", "0", "", "out"}, "run_id: "+invalid, 0)
	check("empty output first", []string{"export", "0", "0", "", "0", "", ""}, invalid, 0)
}
