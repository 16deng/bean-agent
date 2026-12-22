//go:build linux

package mux

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const workerAttachDirEnv = "BEAN_WORKER_ATTACH_DIR"

// WorkerAttachDir returns the private 0700 directory holding worker PTY attach
// sockets. It defaults to ~/.bean/run so an SSH login (often without
// XDG_RUNTIME_DIR) resolves the same socket as the worker process.
func WorkerAttachDir() (string, error) {
	dir := strings.TrimSpace(os.Getenv(workerAttachDirEnv))
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil || strings.TrimSpace(home) == "" {
			return "", errors.New("cannot determine user home directory")
		}
		dir = filepath.Join(home, ".bean", "run")
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", fmt.Errorf("create worker attach dir %s: %w", dir, err)
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return "", err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return "", fmt.Errorf("worker attach dir %s must be a real directory", dir)
	}
	if err := os.Chmod(dir, 0700); err != nil {
		return "", err
	}
	return dir, nil
}

func workerAttachSocketPath(session string) (string, error) {
	if !ValidAttachSession(session) {
		return "", errors.New("invalid worker attach session name")
	}
	dir, err := WorkerAttachDir()
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, "w-"+session+".sock")
	if len(path) > 100 {
		return "", errors.New("worker attach socket path too long; set BEAN_WORKER_ATTACH_DIR to a short directory")
	}
	return path, nil
}

// headlessAttachHost serves the mux attach frame protocol for one worker PTY.
type headlessAttachHost struct {
	session  *HeadlessSession
	listener *net.UnixListener
	sockPath string

	stopOnce sync.Once
	stopCh   chan struct{}
	doneCh   chan struct{}

	clientMu sync.Mutex
	active   *attachedConn
}

func startHeadlessAttach(session *HeadlessSession, name string) (*headlessAttachHost, error) {
	sockPath, err := workerAttachSocketPath(name)
	if err != nil {
		return nil, err
	}
	if _, statErr := os.Lstat(sockPath); statErr == nil {
		if conn, dialErr := net.DialTimeout("unix", sockPath, 200*time.Millisecond); dialErr == nil {
			_ = conn.Close()
			return nil, fmt.Errorf("worker attach session %q is already active", name)
		}
		if rmErr := os.Remove(sockPath); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			return nil, fmt.Errorf("remove stale attach socket %s: %w", sockPath, rmErr)
		}
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: sockPath, Net: "unix"})
	if err != nil {
		return nil, fmt.Errorf("listen worker attach socket: %w", err)
	}
	if err := os.Chmod(sockPath, 0600); err != nil {
		_ = listener.Close()
		_ = os.Remove(sockPath)
		return nil, err
	}
	h := &headlessAttachHost{
		session: session, listener: listener, sockPath: sockPath,
		stopCh: make(chan struct{}), doneCh: make(chan struct{}),
	}
	go h.serve()
	return h, nil
}

func (h *headlessAttachHost) serve() {
	defer close(h.doneCh)
	for {
		conn, err := h.listener.AcceptUnix()
		if err != nil {
			select {
			case <-h.stopCh:
				return
			default:
				continue
			}
		}
		go h.handleConn(conn)
	}
}

func (h *headlessAttachHost) close() {
	if h == nil {
		return
	}
	h.stopOnce.Do(func() {
		close(h.stopCh)
		_ = h.listener.Close()
		h.clientMu.Lock()
		active := h.active
		h.active = nil
		h.clientMu.Unlock()
		if active != nil {
			_ = active.send(frameClosed, []byte("worker session ended"))
			active.close()
		}
		_ = os.Remove(h.sockPath)
	})
	<-h.doneCh
}

func (h *headlessAttachHost) attach(c *attachedConn, rows, cols int) {
	h.clientMu.Lock()
	prev := h.active
	h.active = c
	h.clientMu.Unlock()
	if prev != nil && prev != c {
		_ = prev.send(frameDetached, []byte("detached: another client attached"))
		prev.close()
	}
	_ = h.session.Resize(rows, cols)
	h.pushRender(c)
}

func (h *headlessAttachHost) detach(c *attachedConn) {
	h.clientMu.Lock()
	if h.active == c {
		h.active = nil
	}
	h.clientMu.Unlock()
}

func (h *headlessAttachHost) pushRender(c *attachedConn) {
	if c == nil {
		return
	}
	frame := renderHeadlessFrame(h.session.attachSnapshot())
	_ = c.send(frameRender, frame)
}

func (h *headlessAttachHost) handleConn(conn *net.UnixConn) {
	if err := verifyPeerUID(conn); err != nil {
		_ = conn.Close()
		return
	}
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	typ, payload, err := ReadFrame(conn)
	if err != nil {
		_ = conn.Close()
		return
	}
	_ = conn.SetReadDeadline(time.Time{})
	switch typ {
	case frameStatusReq:
		raw, _ := json.Marshal(h.session.Status())
		_ = WriteFrame(conn, frameStatusResp, raw)
		_ = conn.Close()
		return
	case frameHello:
		rows, cols, ok := DecodeWinsize(payload)
		if !ok {
			_ = conn.Close()
			return
		}
		client := &attachedConn{conn: conn}
		h.attach(client, rows, cols)
		defer func() {
			h.detach(client)
			_ = conn.Close()
		}()
		clientStop := make(chan struct{})
		var stopOnce sync.Once
		stopRender := func() { stopOnce.Do(func() { close(clientStop) }) }
		defer stopRender()
		go func() {
			last := ""
			ticker := time.NewTicker(50 * time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case <-clientStop:
					return
				case <-h.stopCh:
					return
				case <-h.session.Done():
					_ = client.send(frameClosed, []byte("worker session ended"))
					_ = conn.Close()
					return
				case <-ticker.C:
					frame := string(renderHeadlessFrame(h.session.attachSnapshot()))
					if frame == last {
						continue
					}
					if err := client.send(frameRender, []byte(frame)); err != nil {
						return
					}
					last = frame
				}
			}
		}()
		for {
			t, data, readErr := ReadFrame(conn)
			if readErr != nil {
				return
			}
			switch t {
			case frameDetach:
				return
			case frameResize:
				if r, c, ok := DecodeWinsize(data); ok {
					if err := h.session.Resize(r, c); err == nil {
						h.pushRender(client)
					}
				}
			case frameInput:
				if len(data) > 0 {
					_ = h.session.WriteInput(data)
				}
			case frameStatusReq:
				raw, _ := json.Marshal(h.session.Status())
				_ = client.send(frameStatusResp, raw)
			default:
				return
			}
		}
	default:
		_ = conn.Close()
	}
}

func (h *HeadlessSession) attachSnapshot() VTSnapshot {
	return h.session.VT.Snapshot()
}

func renderHeadlessFrame(snap VTSnapshot) []byte {
	var b strings.Builder
	b.Grow(snap.Rows * (snap.Cols + 16))
	b.WriteString("\x1b[?25l")
	for r, line := range snap.Lines {
		fmt.Fprintf(&b, "\x1b[%d;1H%s\x1b[0m\x1b[K", r+1, line)
	}
	b.WriteString("\x1b[0m")
	if snap.ShowCursor && snap.CursorRow >= 0 && snap.CursorRow < snap.Rows && snap.CursorCol >= 0 && snap.CursorCol < snap.Cols {
		fmt.Fprintf(&b, "\x1b[%d;%dH\x1b[?25h", snap.CursorRow+1, snap.CursorCol+1)
	}
	return []byte(b.String())
}

// AttachWorkerSession connects an interactive terminal to a running worker
// headless PTY over the local Unix socket using the mux attach frame protocol.
// Detaching never stops the remote PTY or the worker process.
func AttachWorkerSession(session string, in, out *os.File) error {
	sockPath, err := workerAttachSocketPath(session)
	if err != nil {
		return err
	}
	return attachSocket(sockPath, in, out, false)
}
