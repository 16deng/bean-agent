//go:build linux

package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

const presencePath = "/v1/threads/ledger/follow-presence"

func TestProductionFollowPresenceCLI(t *testing.T) {
	f := titleProject(t)
	f.stop()
	socket := "@bean-follow-test-" + rand.Text()
	listen := "BEAN_FOLLOW_SOCKET=" + socket
	f.start(listen)
	ctx, cancel := context.WithTimeout(t.Context(), 80*time.Second)
	t.Cleanup(cancel)
	owner := client.Client{Addr: f.addr, Token: f.owner}
	call := func(c client.Client, method, path string, body, out any) {
		t.Helper()
		if out == nil {
			out = &json.RawMessage{}
		}
		if err := c.Value(ctx, method, path, body, out); err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
	}
	handoff := func(epoch int, name, token string) client.Client {
		t.Helper()
		var got domain.Coordinator
		call(owner, "POST", "/v1/threads/ledger/main", domain.MainHandoff{ExpectedEpoch: epoch, Name: name, Digest: domain.Hash([]byte(token))}, &got)
		if got.Epoch != epoch+1 || got.Thread != domain.Thread || got.Name != name {
			t.Fatal("unexpected handoff", got)
		}
		return client.Client{Addr: f.addr, Token: token}
	}
	waitPresence(t, ctx, owner, 1, 0)
	assertLocalAttachRefused(t, socket, f.main) // Bootstrap term has no persisted authority.
	main := handoff(1, "local-main", rand.Text()+rand.Text())
	f.call(f.worker, "scope_denied", "follow-presence")
	assertLocalAttachRefused(t, socket, f.worker)
	call(owner, "PUT", "/v1/threads/ledger/native-sessions/native-"+strings.Repeat("a", 64),
		domain.NativeObservation{Kind: "ready", PID: os.Getpid(), CLI: "synthetic"}, nil)
	waitPresence(t, ctx, main, 2, 0)

	var plan domain.Plan
	call(main, "POST", "/v1/plans/ledger/revisions", domain.DraftInput{Spec: domain.Spec{
		Path: domain.Report, Operation: domain.FirstLine, Title: "三月账本导出", Acceptor: "main",
		Output: domain.VersionPath, Follow: domain.FollowVerifyDeliveredOnce,
	}}, &plan)
	f.call(f.owner, "", "approve", "1", plan.Digest)
	f.call(main.Token, "", "delegate", "1", plan.Digest)
	call(owner, "PUT", "/v1/threads/ledger/follow-selections/1", domain.FollowSelectionInput{Run: 1, Digest: plan.Digest}, nil)
	delivery := f.call(f.worker, "", "fixture-worker", "1")
	if delivery["candidate_sha256"] != domain.Hash([]byte(after)) {
		t.Fatal("fixed worker did not deliver the expected candidate", delivery)
	}
	db, err := pgx.Connect(ctx, f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(ctx)
	snapshot := func() [3]int {
		t.Helper()
		var counts [3]int
		if err := db.QueryRow(ctx, `SELECT (SELECT count(*) FROM bean_follow_receipts), (SELECT count(*) FROM bean_runs),
			(SELECT count(*) FROM bean_events)`).Scan(&counts[0], &counts[1], &counts[2]); err != nil {
			t.Fatal(err)
		}
		return counts
	}
	refuseClaim := func(c client.Client, epoch int) {
		t.Helper()
		before := snapshot()
		request := domain.FollowClaimInput{Revision: 1, ExpectedRun: 1, ExpectedEpoch: epoch}
		if _, err := c.Call(ctx, "POST", "/v1/threads/ledger/follow-claim", request); err != domain.FollowObservationBlocked {
			t.Fatal("fresh verification had no trustworthy idle state", err)
		}
		if _, err := c.Call(ctx, "POST", "/v1/threads/ledger/follow-claim", map[string]any{"revision": 1, "expected_epoch": epoch, "idle": true}); err != domain.Invalid {
			t.Fatal("ordinary claim supplied activity", err)
		}
		if after := snapshot(); before != after || after[0] != 0 || after[1] != 1 {
			t.Fatalf("refusals changed receipts, Runs or events: before=%v after=%v", before, after)
		}
	}
	refuseClaim(main, 2)
	first := startPresenceMCP(t, ctx, main, socket)
	waitPresence(t, ctx, main, 2, 0)
	first.initialize(t)
	firstView := waitPresence(t, ctx, main, 2, first.cmd.Process.Pid)
	cliView := f.call(main.Token, "", "follow-presence")
	if cliView["pid"] != float64(first.cmd.Process.Pid) || cliView["activity"] != "unknown" {
		t.Fatal("CLI did not expose the kernel peer with the unknown activity state", cliView)
	}
	refuseClaim(main, 2)
	first.close(t, false)
	waitPresence(t, ctx, main, 2, 0)

	stalled := startPresenceMCP(t, ctx, main, socket)
	stalled.initialize(t)
	waitPresence(t, ctx, main, 2, stalled.cmd.Process.Pid)
	if err := stalled.cmd.Process.Signal(syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	waitPresence(t, ctx, main, 2, 0)
	refuseClaim(main, 2)
	stalled.close(t, true)

	old := startPresenceMCP(t, ctx, main, socket)
	old.initialize(t)
	waitPresence(t, ctx, main, 2, old.cmd.Process.Pid)
	next := handoff(2, "next-main", rand.Text()+rand.Text())
	waitPresence(t, ctx, next, 3, 0)
	f.call(main.Token, "unauthenticated", "follow-presence")
	refuseClaim(next, 3)
	old.close(t, false)

	last := startPresenceMCP(t, ctx, next, socket)
	last.initialize(t)
	waitPresence(t, ctx, next, 3, last.cmd.Process.Pid)
	beforeRestart := snapshot()
	f.stop()
	f.start(listen)
	next.Addr = f.addr
	waitPresence(t, ctx, next, 3, 0)
	refuseClaim(next, 3)
	last.close(t, false)
	current := startPresenceMCP(t, ctx, next, socket)
	current.initialize(t)
	lastView := waitPresence(t, ctx, next, 3, current.cmd.Process.Pid)
	refuseClaim(next, 3)
	if afterRestart := snapshot(); afterRestart != beforeRestart {
		t.Fatal("transient observations changed persisted state", beforeRestart, afterRestart)
	}
	t.Logf("local bridge peer PID %d in epoch %d, then PID %d in epoch %d after service restart; activity unknown; delivered candidate %s; follow receipts 0, Runs 1",
		firstView.PID, firstView.Main.Epoch, lastView.PID, lastView.Main.Epoch, delivery["candidate_sha256"])
}

func assertLocalAttachRefused(t *testing.T, socket, token string) {
	t.Helper()
	c, err := net.DialTimeout("unix", socket, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err = c.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err = fmt.Fprintln(c, token); err != nil {
		t.Fatal(err)
	}
	var b [1]byte
	if _, err = c.Read(b[:]); !errors.Is(err, io.EOF) {
		t.Fatal("unauthorized or unpersisted main received a challenge", err)
	}
}

func waitPresence(t *testing.T, ctx context.Context, c client.Client, epoch, pid int) domain.MainPresence {
	t.Helper()
	wait, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	tick := time.NewTicker(40 * time.Millisecond)
	defer tick.Stop()
	want := "unavailable"
	if pid > 0 {
		want = "connected"
	}
	for {
		var got domain.MainPresence
		if err := c.Value(wait, "GET", presencePath, nil, &got); err != nil {
			t.Fatal("read local presence", err)
		}
		if got.Main.Thread != domain.Thread || got.Main.Epoch != epoch || got.Activity != "unknown" {
			t.Fatal("wrong term or inferred activity", got)
		}
		if got.Connection == want && got.PID == pid {
			if pid == 0 && (got.Source != "" || got.ObservedAt != nil) {
				t.Fatal("stale connection metadata survived", got)
			}
			if pid > 0 && (got.Source != "local-runtime-socket" || got.ObservedAt == nil || got.ObservedAt.IsZero()) {
				t.Fatal("live connection lacks its trusted metadata", got)
			}
			return got
		}
		select {
		case <-wait.Done():
			t.Fatalf("want %s PID %d, got %+v", want, pid, got)
		case <-tick.C:
		}
	}
}

type presenceMCP struct {
	cmd    *exec.Cmd
	in     io.WriteCloser
	out    *bufio.Reader
	closed bool
}

func startPresenceMCP(t *testing.T, ctx context.Context, c client.Client, socket string) *presenceMCP {
	t.Helper()
	prog, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, prog, "mcp")
	cmd.Env = []string{"BEAN_TEST_CLI=1", "BEAN_TOKEN=" + c.Token, "BEAN_ADDR=" + c.Addr, "BEAN_FOLLOW_SOCKET=" + socket}
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	bridge := &presenceMCP{cmd: cmd, in: in, out: bufio.NewReader(out)}
	t.Cleanup(func() { bridge.close(t, true) })
	return bridge
}

func (p *presenceMCP) initialize(t *testing.T) {
	t.Helper()
	if _, err := fmt.Fprintln(p.in, mcpInitialize); err != nil {
		t.Fatal(err)
	}
	line, err := p.out.ReadString('\n')
	if err != nil || !strings.Contains(line, `"id":"init"`) || !strings.Contains(line, `"result":`) {
		t.Fatal("MCP initialization failed", err, line)
	}
}

func (p *presenceMCP) close(t *testing.T, kill bool) {
	t.Helper()
	if p.closed {
		return
	}
	p.closed = true
	if kill {
		_ = p.cmd.Process.Kill()
	}
	_ = p.in.Close()
	if err := p.cmd.Wait(); err != nil && !kill {
		t.Fatal("MCP bridge exit", err)
	}
}
