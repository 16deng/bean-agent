//go:build linux

package mux

import (
	"os"
	"strings"
	"testing"
	"time"
)

func readAttachRenderContaining(t *testing.T, c *DaemonClient, want string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	var seen strings.Builder
	for time.Now().Before(deadline) {
		typ, payload, err := c.ReadFrame(500 * time.Millisecond)
		if err != nil {
			continue
		}
		if typ == frameRender {
			seen.Write(payload)
			if strings.Contains(seen.String(), want) {
				return
			}
		}
	}
	t.Fatalf("attach render never contained %q; saw %q", want, seen.String())
}

func TestHeadlessAttachProtocolAndDetachKeepsRemotePTYAlive(t *testing.T) {
	attachDir, err := os.MkdirTemp("", "bw-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(attachDir) })
	t.Setenv(workerAttachDirEnv, attachDir)
	session := "pty_" + strings.Repeat("a", 24)
	h, err := StartHeadlessSession(HeadlessSpec{
		ID: "run_attach_fixture", Name: session, Role: "worker", Dir: t.TempDir(),
		Argv: []string{"/bin/sh", "-c", `printf 'Do you want to proceed?\n'; read line; printf 'answer:%s\n' "$line"; sleep 30`},
		Rows: 24, Cols: 80, Attach: true,
	})
	if err != nil {
		t.Fatalf("StartHeadlessSession: %v", err)
	}
	defer func() { _ = h.Close() }()

	waitHeadless(t, h, 2*time.Second, func(s HeadlessStatus) bool {
		return s.State == StateBlocked && s.Source == SignalPTY
	})
	sockPath, err := workerAttachSocketPath(session)
	if err != nil {
		t.Fatalf("workerAttachSocketPath: %v", err)
	}
	c1, err := DialDaemonClient(sockPath, 24, 80)
	if err != nil {
		t.Fatalf("DialDaemonClient: %v", err)
	}
	readAttachRenderContaining(t, c1, "Do you want to proceed?")
	if err := c1.SendInput([]byte("yes\n")); err != nil {
		t.Fatalf("SendInput: %v", err)
	}
	readAttachRenderContaining(t, c1, "answer:yes")

	// Resizing through the attach protocol updates the actual PTY/status geometry.
	if err := c1.Resize(30, 100); err != nil {
		t.Fatalf("Resize: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		st := h.Status()
		if st.Rows == 30 && st.Cols == 100 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("attach resize did not reach PTY status: %+v", st)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := c1.Detach(); err != nil {
		t.Fatalf("Detach: %v", err)
	}
	_ = c1.Close()
	time.Sleep(150 * time.Millisecond)
	if st := h.Status(); st.Exited {
		t.Fatalf("detach stopped the remote PTY: %+v", st)
	}
	select {
	case <-h.Done():
		t.Fatal("remote PTY exited on detach")
	default:
	}

	// A new client can reattach to the still-running PTY and sees its screen.
	c2, err := DialDaemonClient(sockPath, 24, 80)
	if err != nil {
		t.Fatalf("re-attach DialDaemonClient: %v", err)
	}
	defer c2.Close()
	readAttachRenderContaining(t, c2, "answer:yes")
	_ = c2.Detach()
}

func TestSSHTakeoverValidationAndArgv(t *testing.T) {
	orig := runSSHTakeoverCommand
	defer func() { runSSHTakeoverCommand = orig }()
	called := 0
	var gotHost, gotSession string
	runSSHTakeoverCommand = func(host, session string, _, _ *os.File) error {
		called++
		gotHost, gotSession = host, session
		return nil
	}
	if err := runSSHTakeover(SSHAttachRequest{Host: "-oProxyCommand=sh", Session: "pty_abc"}, nil, nil); err == nil || called != 0 {
		t.Fatalf("invalid SSH request executed: err=%v called=%d", err, called)
	}
	if err := runSSHTakeover(SSHAttachRequest{Host: "alice@worker", Session: "pty_abc"}, nil, nil); err != nil || called != 1 || gotHost != "alice@worker" || gotSession != "pty_abc" {
		t.Fatalf("valid SSH request: err=%v called=%d host=%q session=%q", err, called, gotHost, gotSession)
	}
	got := sshTakeoverArgv("alice@worker", "pty_abc")
	want := []string{"-t", "alice@worker", "bean-worker", "attach", "pty_abc"}
	if len(got) != len(want) {
		t.Fatalf("argv = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("argv = %v, want %v", got, want)
		}
	}
}
