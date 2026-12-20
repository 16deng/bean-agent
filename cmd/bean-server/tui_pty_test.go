//go:build linux || darwin

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
)

// TestTUIForegroundPTY drives the race-built CLI on a controlling terminal
// against the PostgreSQL fixture. It requires Python 3.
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

	// Use the same approved title transformation with a separate source
	// snapshot. Both deliveries must be readable from their own version paths.
	const secondInput = "# 账本导出\n\n金额合计 34.75。\n"
	const secondText = "# 三月账本导出\n\n金额合计 34.75。\n"
	secondDigest := domain.Hash([]byte(secondText))
	put(t, f.root, domain.Report, secondInput)
	f.call(f.main, "", "delegate", "1", h)
	worker := client.Client{Addr: f.addr, Token: f.worker}
	seedCtx, stopSeed := context.WithTimeout(t.Context(), 30*time.Second)
	defer stopSeed()
	var work domain.Work
	if err := worker.Value(seedCtx, "POST", "/v1/runs/2/claim", nil, &work); err != nil || string(work.Input) != secondInput || work.InputHash != domain.Hash([]byte(secondInput)) {
		t.Fatalf("second run did not claim its exact source: %v", err)
	}
	var written domain.Delivery
	if err := worker.Value(seedCtx, "POST", "/v1/runs/2/start", map[string]string{"sha256": work.InputHash}, &written); err != nil {
		t.Fatal(err)
	}
	if _, err := worker.Call(seedCtx, "POST", "/v1/runs/2/complete", map[string][]byte{"candidate": []byte(secondText)}); err != nil {
		t.Fatal(err)
	}
	f.call(f.worker, "", "publish", "2")
	secondPath := domain.VersionFile(2)
	fileIs(t, f.root, secondPath, secondText)
	put(t, f.root, domain.Report, before)

	c := client.Client{Addr: f.addr, Token: f.owner}
	receipt := seedTUIReceipt(t, c)
	readReceipts := func() domain.NativeSessionList {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		var list domain.NativeSessionList
		if err := c.Value(ctx, "GET", "/v1/threads/ledger/native-sessions", nil, &list); err != nil {
			t.Fatal(err)
		}
		return list
	}
	originalReceipts := readReceipts()
	f.stop()
	f.start()
	// f.start may assign a new address; use the restarted live API below.
	c.Addr = f.addr
	if originalReceipts.ThreadID != domain.Thread || !reflect.DeepEqual(originalReceipts.Sessions, []domain.NativeSession{receipt}) || !reflect.DeepEqual(originalReceipts, readReceipts()) {
		t.Fatal("native receipt did not persist across service restart")
	}
	status := f.call(f.owner, "", "status")
	if status["run_count"] != 2.0 || status["approval_count"] != 1.0 {
		t.Fatal("fixture lacks two runs under the approved revision")
	}
	secondDelivery := f.call(f.owner, "", "delivery", "2")
	if secondDelivery["actual_path"] != secondPath || secondDelivery["run_state"] != "succeeded" {
		t.Fatal("fixture lacks the second completed version")
	}
	inbox := f.call(f.owner, "", "inbox")
	delivery := f.call(f.owner, "", "delivery", "1")
	path := domain.VersionFile(1)
	if delivery["actual_path"] != path || delivery["issue_state"] != "accepted" || delivery["run_state"] != "succeeded" || delivery["accepted_sha256"] != expectedHash {
		t.Fatal("fixture lacks the expected accepted delivery")
	}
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
		"second_path": secondPath, "second_digest": secondDigest,
		"second_input_digest": domain.Hash([]byte(secondInput)), "second_file": secondText,
		"receipt_process": fmt.Sprintf("%s · PID %d", receipt.CLI, receipt.PID),
		"receipt_launch":  "Launch " + receipt.LaunchID,
		"receipt_ready":   fmt.Sprintf("Ready receipt: %v", receipt.ReadyAt),
		"receipt_exit":    fmt.Sprintf("Exit receipt: %v", *receipt.ExitedAt),
		"receipt_code":    fmt.Sprintf("Exit code: %d", *receipt.ExitCode),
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
		"BEAN_TUI_TEST_MAIN=" + f.main,
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("foreground TUI checks: %v\n%s", err, out)
	}
	if !reflect.DeepEqual(status, f.call(f.owner, "", "status")) ||
		!reflect.DeepEqual(originalComments, comments()) ||
		!reflect.DeepEqual(delivery, f.call(f.owner, "", "delivery", "1")) ||
		!reflect.DeepEqual(secondDelivery, f.call(f.owner, "", "delivery", "2")) ||
		!reflect.DeepEqual(inbox, f.call(f.owner, "", "inbox")) ||
		!reflect.DeepEqual(originalReceipts, readReceipts()) {
		t.Fatal("TUI interaction changed fixture state")
	}
	fileIs(t, f.root, domain.Report, before)
	fileIs(t, f.root, path, after)
	fileIs(t, f.root, secondPath, secondText)
}

func seedTUIReceipt(t *testing.T, c client.Client) domain.NativeSession {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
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
	if line, err := bufio.NewReader(stdout).ReadString('\n'); err != nil || line != "ready\n" {
		t.Fatalf("native child handshake failed: %v", err)
	}
	id := "native-" + domain.Hash([]byte(t.Name()))
	path := "/v1/threads/ledger/native-sessions/" + id
	o := domain.NativeObservation{Kind: "ready", CLI: "fixture", PID: cmd.Process.Pid}
	var ready, ended domain.NativeSession
	if err := c.Value(ctx, "PUT", path, o, &ready); err != nil {
		t.Fatal(err)
	}
	if err := stdin.Close(); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err == nil || cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 23 {
		t.Fatalf("native child did not exit as expected: %v", err)
	}
	code := cmd.ProcessState.ExitCode()
	o.Kind, o.ExitCode = "exit", &code
	if err := c.Value(ctx, "PUT", path, o, &ended); err != nil {
		t.Fatal(err)
	}
	if ended.LaunchID != id || ended.CLI != o.CLI || ended.PID != o.PID || ended.ReadyAt.IsZero() || !ended.ReadyAt.Equal(ready.ReadyAt) || ended.ExitedAt == nil || ended.ExitedAt.IsZero() || ended.ExitCode == nil || *ended.ExitCode != code {
		t.Fatal("native receipt does not match the observed child")
	}
	return ended
}
