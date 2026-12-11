//go:build linux || darwin

package main

import (
	"context"
	"encoding/json"
	"net"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
)

// TestTUIForegroundPTY requires the existing PostgreSQL test harness and
// Python 3. This test has not been executed as part of the supplied change.
func TestTUIForegroundPTY(t *testing.T) {
	f := titleProject(t)
	host, _, err := net.SplitHostPort(f.addr)
	if err != nil || net.ParseIP(host) == nil || !net.ParseIP(host).IsLoopback() {
		t.Fatal("expected a loopback fixture service")
	}
	const ownerComment = "TUI original owner comment"
	const mainComment = "主会话原评论"
	f.call(f.owner, "", "comment", ownerComment)
	f.call(f.main, "", "comment", mainComment)
	h := plan(t, f, true)
	f.call(f.main, "", "delegate", "1", h)
	f.call(f.worker, "", "fixture-worker", "1")
	f.call(f.main, "", "accept", "1", expectedHash)

	status := f.call(f.owner, "", "status")
	if status["run_count"] != 1.0 || status["approval_count"] != 1.0 {
		t.Fatal("fixture lacks the expected approved run")
	}
	delivery := f.call(f.owner, "", "delivery", "1")
	path := domain.VersionFile(1)
	if delivery["actual_path"] != path || delivery["issue_state"] != "accepted" || delivery["run_state"] != "succeeded" || delivery["accepted_sha256"] != expectedHash {
		t.Fatal("fixture lacks the expected accepted delivery")
	}
	c := client.Client{Addr: f.addr, Token: f.owner}
	comments := func() any {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		var v any
		if err := c.Value(ctx, "GET", "/v1/threads/ledger/comments", nil, &v); err != nil {
			t.Fatal("could not read fixture comments")
		}
		return v
	}
	originalComments := comments()

	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(t.TempDir(), "bean")
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	build := exec.CommandContext(ctx, "go", "build", "-race", "-o", binary, "./cmd/bean")
	build.Dir = repo
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build bean: %v\n%s", err, out)
	}
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Fatal("python3 is required for the foreground TUI acceptance test")
	}
	expect, err := json.Marshal(map[string]string{
		"path": path, "digest": expectedHash, "input_digest": domain.Hash([]byte(before)),
		"owner_comment": ownerComment, "main_comment": mainComment, "file": after,
	})
	if err != nil {
		t.Fatal(err)
	}
	ptyCtx, stopPTY := context.WithTimeout(t.Context(), 2*time.Minute)
	defer stopPTY()
	cmd := exec.CommandContext(ptyCtx, python, filepath.Join(repo, "scripts", "test-tui-pty.py"), "--bean", binary)
	cmd.Dir = f.root
	cmd.Env = []string{
		"PATH=/usr/bin:/bin", "HOME=" + f.root, "TERM=xterm", "LC_ALL=C",
		"BEAN_ADDR=" + f.addr, "BEAN_TUI_TEST_OWNER=" + f.owner,
		"BEAN_TUI_TEST_WORKER=" + f.worker, "BEAN_TUI_TEST_EXPECT=" + string(expect),
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("foreground TUI checks: %v\n%s", err, out)
	}
	if !reflect.DeepEqual(status, f.call(f.owner, "", "status")) ||
		!reflect.DeepEqual(originalComments, comments()) ||
		!reflect.DeepEqual(delivery, f.call(f.owner, "", "delivery", "1")) {
		t.Fatal("TUI interaction changed fixture state")
	}
	fileIs(t, f.root, domain.Report, before)
	fileIs(t, f.root, path, after)
}
