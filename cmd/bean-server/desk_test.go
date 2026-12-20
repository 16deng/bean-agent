//go:build linux || darwin

package main

import (
	"os"
	"os/exec"
	"reflect"
	"testing"

	"github.com/16deng/bean-agent/internal/domain"
)

func TestDeskPendingFromCLI(t *testing.T) {
	f := titleProject(t)
	pending := func(token string) []any {
		t.Helper()
		desk := f.call(token, "", "desk")
		entries, ok := desk["pending"].([]any)
		if !ok || desk["thread_id"] != domain.Thread || len(desk) != 2 {
			t.Fatalf("unexpected desk metadata: %v", desk)
		}
		return entries
	}
	if len(pending(f.owner)) != 0 || len(pending(f.main)) != 0 {
		t.Fatal("an unapproved discussion has pending deliveries")
	}
	f.call(f.worker, "scope_denied", "desk")

	h := plan(t, f, true)
	f.call(f.main, "", "delegate", "1", h)
	if len(pending(f.main)) != 0 {
		t.Fatal("a queued run appeared before publication")
	}
	f.call(f.worker, "", "fixture-worker", "1")
	want := []any{map[string]any{
		"issue_id": 1.0, "run_id": 1.0, "revision": 1.0,
		"candidate_sha256": expectedHash, "actual_path": domain.VersionFile(1),
	}}
	if got := pending(f.main); !reflect.DeepEqual(got, want) || len(pending(f.owner)) != 0 {
		t.Fatalf("current main's published delivery: %v", got)
	}

	f.stop()
	f.start()
	if !reflect.DeepEqual(pending(f.main), want) || f.call(f.main, "", "status")["run_count"] != 1.0 {
		t.Fatal("a repeated desk read changed the original task")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	open := exec.CommandContext(t.Context(), exe, "open", "1")
	open.Env = []string{"BEAN_TEST_CLI=1", "BEAN_ADDR=" + f.addr, "BEAN_TOKEN=" + f.main}
	if data, err := open.Output(); err != nil || string(data) != after {
		t.Fatalf("reopened delivery = %q (%v)", data, err)
	}

	draft := f.call(f.main, "", "draft", "独立审阅", "owner", "version")
	hash := draft["sha256"].(string)
	f.call(f.owner, "", "approve", "2", hash)
	if len(pending(f.main)) != 0 {
		t.Fatal("the old approved revision still appears on the desk")
	}
	f.call(f.main, "", "delegate", "2", hash)
	delivered := f.call(f.worker, "", "fixture-worker", "2")
	got := pending(f.owner)
	if len(got) != 1 || got[0].(map[string]any)["candidate_sha256"] != delivered["candidate_sha256"] || len(pending(f.main)) != 0 {
		t.Fatalf("owner's pending delivery: %v", got)
	}
	f.call(f.owner, "", "accept", "2", delivered["candidate_sha256"].(string))
	if len(pending(f.owner)) != 0 {
		t.Fatal("signed delivery remained pending")
	}
}
