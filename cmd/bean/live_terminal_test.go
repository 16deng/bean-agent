//go:build linux || darwin

package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/outbox"
)

func TestLiveDeliveryNoticeReplay(t *testing.T) {
	f := codingProject(t)
	sel, _ := codePlan(t, f)
	f.call(f.main, "", "delegate", "1", sel.Digest)
	proxy := loseFirstReply(t, f.addr, func(path string) bool { return strings.HasSuffix(path, "/publish") })
	worker := client.Client{Addr: proxy.addr, Token: f.worker}
	ctx := t.Context()
	var job domain.Work
	if err := worker.Value(ctx, "POST", "/v1/runs/1/claim", nil, &job); err != nil {
		t.Fatal(err)
	}
	if _, err := worker.Call(ctx, "POST", "/v1/runs/1/start", map[string]string{"sha256": job.InputHash}); err != nil {
		t.Fatal(err)
	}
	code := bytes.Replace(job.Input, []byte("day > start && day <= next"), []byte("day >= start && day < next"), 1)
	box, err := outbox.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer box.Close()
	key := outbox.Key{Run: 1, Attempt: job.Attempt}
	if _, err := box.Save(key, code); err != nil {
		t.Fatal(err)
	}
	var transcript bytes.Buffer
	// Leave the display unread while both sends run. Even a blocked terminal
	// must allow the worker to publish and clear its durable outbox.
	reader, writer := io.Pipe()
	defer reader.Close()
	defer writer.Close()
	terminal := newLiveTerminal(client.Client{Addr: f.addr, Token: f.main}, writer)
	finishDisplay := terminal.showNotices(ctx)
	if _, err := box.ResendWithProgress(ctx, worker, key, terminal.progress); !errors.Is(err, client.ErrNoReply) {
		t.Fatal("expected a lost publication reply", err)
	}
	if err := terminal.preview(ctx); err != domain.Pending || strings.Contains(transcript.String(), "可验收") {
		t.Fatalf("advertised unconfirmed file: %v %s", err, transcript.String())
	}
	result, err := box.ResendWithProgress(ctx, worker, key, terminal.progress)
	if err != nil || result.Receipt.State != "already_applied" {
		t.Fatal("expected a successful replay", result, err)
	}
	terminal.progress(result)
	if _, err := box.Load(key); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("blocked display held up outbox cleanup: %v", err)
	}
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		io.Copy(&transcript, reader)
	}()
	finishDisplay()
	writer.Close()
	<-drained
	terminal.out = &transcript
	if strings.Count(transcript.String(), "可验收") != 1 || strings.Count(transcript.String(), "等待写回") != 1 {
		t.Fatalf("wrong number of notices: %s", transcript.String())
	}
	input := []string{"/open", "继续我的问题"}
	terminal.readLine = func(context.Context) (string, error) {
		line := input[0]
		input = input[1:]
		return line, nil
	}
	if line, err := terminal.ask(ctx, 1); err != nil || line != "继续我的问题" ||
		!bytes.Contains(transcript.Bytes(), code) || !strings.Contains(transcript.String(), domain.Hash(code)) {
		t.Fatalf("preview or following question lost: %v, %q, %s", err, line, transcript.String())
	}
	v, err := terminal.main.InspectRun(ctx, 1)
	if err != nil || v.AcceptedHash != "" || v.Tests == nil || v.Tests.After.Exit != 0 {
		t.Fatal("preview must leave tested version unsigned", err)
	}
	put(t, f.root, result.Write.Path, "changed by user\n")
	if err := terminal.preview(ctx); err != domain.BadArtifact {
		t.Fatalf("opened a changed version: %v", err)
	}
}

func TestLiveDeliveryDraftPTY(t *testing.T) {
	if fd, err := strconv.Atoi(os.Getenv("BEAN_TEST_LIVE_DRAFT_FD")); err == nil {
		terminal := newLiveTerminal(client.Client{}, os.Stderr)
		closeEditor, err := terminal.connectInput(t.Context(), os.Stdin, os.Stderr)
		if err != nil {
			t.Fatal(err)
		}
		defer closeEditor()
		defer terminal.showNotices(t.Context())()
		turn, cancel := context.WithCancel(t.Context())
		defer cancel()
		control := os.NewFile(uintptr(fd), "publish after draft")
		defer control.Close()
		go func() {
			var signal [1]byte
			if _, err := control.Read(signal[:]); err == nil {
				if signal[0] == 'c' {
					cancel()
					return
				}
				terminal.progress(outbox.Returned{Write: domain.WriteReceipt{Run: 1, Path: domain.CodingFile(1)}})
			}
		}()
		line, err := terminal.ask(turn, 1)
		if turn.Err() != nil && errors.Is(err, context.Canceled) {
			return
		}
		if err != nil || line != "第一句接着写" {
			t.Fatalf("draft changed: %q, %v", line, err)
		}
		return
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	for _, action := range []string{"publish", "cancel"} {
		cmd := exec.CommandContext(ctx, "python3", "../../scripts/test-live-draft-pty.py", os.Args[0], action)
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("draft PTY %s: %v: %s", action, err, output)
		}
	}
}
