//go:build linux

package mux

import (
	"bytes"
	"encoding/binary"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func waitForRenderContaining(t *testing.T, client *DaemonClient, substr string, timeout time.Duration) string {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var last string
	for time.Now().Before(deadline) {
		typ, payload, err := client.ReadFrame(500 * time.Millisecond)
		if err != nil {
			continue
		}
		if typ == frameRender {
			last = string(payload)
			if strings.Contains(last, substr) {
				return last
			}
		}
	}
	t.Fatalf("timed out waiting for render containing %q (last=%q)", substr, last[max(0, len(last)-300):])
	return ""
}

func TestMuxDaemonDesktopToMobileHandoffAndDetach(t *testing.T) {
	daemonDir := filepath.Join(t.TempDir(), "muxd")
	t.Setenv(daemonDirEnv, daemonDir)
	workDir := t.TempDir()

	// 1. Start persistent daemon hosting an interactive /bin/sh.
	d, err := StartDaemon(DaemonOptions{
		Name:    "phone-pc-demo",
		Dir:     workDir,
		MainCmd: "/bin/sh",
	})
	if err != nil {
		t.Fatalf("StartDaemon: %v", err)
	}
	defer d.Close()

	// 2. Duplicate active daemon name must be rejected.
	if _, err := StartDaemon(DaemonOptions{Name: "phone-pc-demo", Dir: workDir, MainCmd: "/bin/sh"}); err == nil {
		t.Fatal("expected duplicate active daemon name to be rejected")
	}

	// 3. `bean mux ls` reports the detached daemon.
	var lsOut bytes.Buffer
	if err := Command([]string{"ls"}, nil, &lsOut, &lsOut); err != nil {
		t.Fatalf("bean mux ls: %v", err)
	}
	if !strings.Contains(lsOut.String(), "phone-pc-demo") || !strings.Contains(lsOut.String(), "detached") {
		t.Fatalf("unexpected ls output: %q", lsOut.String())
	}

	// 4. Desktop client A (100x30) attaches, sets a shell variable, and detaches.
	desktopA, err := DialDaemonClient(d.SocketPath(), 30, 100)
	if err != nil {
		t.Fatalf("dial desktop A: %v", err)
	}
	if err := desktopA.SendInput([]byte("export HERDR_LIVE=from_desktop_42; echo DESKTOP_OK\r")); err != nil {
		t.Fatal(err)
	}
	waitForRenderContaining(t, desktopA, "DESKTOP_OK", 4*time.Second)

	if err := desktopA.Detach(); err != nil {
		t.Fatal(err)
	}
	_ = desktopA.Close()
	time.Sleep(80 * time.Millisecond)
	if info := d.Info(); info.Attached || info.Sessions != 1 {
		t.Fatalf("expected detached daemon with 1 live session, got %+v", info)
	}

	// 5. Mobile narrow-screen client B (42x24) attaches to the exact same live PTY
	// and reads back the environment variable set by desktop client A.
	mobileB, err := DialDaemonClient(d.SocketPath(), 24, 42)
	if err != nil {
		t.Fatalf("dial mobile B: %v", err)
	}
	defer mobileB.Close()
	if err := mobileB.SendInput([]byte("echo MOBILE_SEES=$HERDR_LIVE\r")); err != nil {
		t.Fatal(err)
	}
	waitForRenderContaining(t, mobileB, "MOBILE_SEES=from_desktop_42", 4*time.Second)

	// Confirm daemon adopted mobile narrow geometry (cols=42 -> sidebar auto-hidden).
	d.app.mu.Lock()
	gotRows, gotCols := d.app.rows, d.app.cols
	sw, _, _, _, _ := d.app.paneGeometry()
	d.app.mu.Unlock()
	if gotRows != 24 || gotCols != 42 || sw != 0 {
		t.Fatalf("expected mobile narrow geometry (24x42, sidebarW=0), got %dx%d sidebarW=%d", gotRows, gotCols, sw)
	}

	// 6. Desktop client C attaches while mobile B is still connected -> seamless handoff.
	desktopC, err := DialDaemonClient(d.SocketPath(), 32, 110)
	if err != nil {
		t.Fatalf("dial desktop C: %v", err)
	}
	defer desktopC.Close()

	// Mobile B must receive frameDetached notification.
	gotDetached := false
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		typ, payload, readErr := mobileB.ReadFrame(500 * time.Millisecond)
		if readErr != nil {
			break
		}
		if typ == frameDetached && strings.Contains(string(payload), "another client") {
			gotDetached = true
			break
		}
	}
	if !gotDetached {
		t.Fatal("expected replaced mobile client to receive frameDetached notice")
	}

	// Desktop C can keep using the live session, and Ctrl+G followed by 'D' detaches without killing daemon.
	if err := desktopC.SendInput([]byte("echo HANDOFF_OK\r")); err != nil {
		t.Fatal(err)
	}
	waitForRenderContaining(t, desktopC, "HANDOFF_OK", 4*time.Second)
	if err := desktopC.SendInput([]byte{0x02, 's'}); err != nil { // prefix (Ctrl+B) + s -> focusSidebar
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	if err := desktopC.SendInput([]byte("D")); err != nil { // D -> detach
		t.Fatal(err)
	}
	detachedViaKey := false
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		typ, _, readErr := desktopC.ReadFrame(500 * time.Millisecond)
		if readErr != nil {
			break
		}
		if typ == frameDetached {
			detachedViaKey = true
			break
		}
	}
	if !detachedViaKey {
		t.Fatal("expected Ctrl+G D to detach client while keeping daemon alive")
	}

	// 7. Malformed oversized frame from a rogue client closes only that client; daemon stays healthy.
	rogue, err := net.DialTimeout("unix", d.SocketPath(), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	var huge [5]byte
	huge[0] = frameHello
	binary.BigEndian.PutUint32(huge[1:], maxAttachFrameBytes+99)
	_, _ = rogue.Write(huge[:])
	_ = rogue.Close()
	time.Sleep(50 * time.Millisecond)

	if _, err := queryDaemonInfo(d.SocketPath()); err != nil {
		t.Fatalf("daemon should remain healthy after rogue frame: %v", err)
	}

	// 8. StopDaemon shuts down daemon cleanly and removes socket.
	if err := StopDaemon("phone-pc-demo"); err != nil {
		t.Fatalf("StopDaemon: %v", err)
	}
	d.Wait()
	if _, err := os.Lstat(d.SocketPath()); !os.IsNotExist(err) {
		t.Fatalf("expected daemon socket removed after stop, stat err=%v", err)
	}
}

func TestMuxDaemonRejectionsAndStaleSocketCleanup(t *testing.T) {
	daemonDir := filepath.Join(t.TempDir(), "muxd")
	t.Setenv(daemonDirEnv, daemonDir)

	if _, err := resolveAttachSocket(""); err == nil {
		t.Fatal("expected attach with no active daemon to fail")
	}
	if _, err := resolveAttachSocket("nonexistent"); err == nil {
		t.Fatal("expected attach to nonexistent daemon to fail")
	}
	if _, err := StartDaemon(DaemonOptions{Name: "../escape", Dir: t.TempDir(), MainCmd: "/bin/sh"}); err == nil {
		t.Fatal("expected invalid daemon name to be rejected")
	}

	// Place a stale socket file and verify StartDaemon cleans it up cleanly.
	if err := os.MkdirAll(daemonDir, 0700); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(daemonDir, "stale-demo.sock")
	if err := os.WriteFile(stale, nil, 0600); err != nil {
		t.Fatal(err)
	}
	d, err := StartDaemon(DaemonOptions{Name: "stale-demo", Dir: t.TempDir(), MainCmd: "/bin/sh"})
	if err != nil {
		t.Fatalf("expected StartDaemon to recover stale socket, got %v", err)
	}
	d.Close()
}
