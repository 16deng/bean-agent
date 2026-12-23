//go:build linux

package mux

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
	"golang.org/x/term"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/project"
)

const daemonDirEnv = "BEAN_MUX_DAEMON_DIR"

// DefaultDaemonDir returns the private 0700 directory for persistent mux sockets.
func DefaultDaemonDir() (string, error) {
	dir := strings.TrimSpace(os.Getenv(daemonDirEnv))
	if dir == "" {
		if rt := strings.TrimSpace(os.Getenv("XDG_RUNTIME_DIR")); rt != "" {
			dir = filepath.Join(rt, "bean-mux")
		} else {
			cache, err := os.UserCacheDir()
			if err != nil {
				return "", fmt.Errorf("resolve daemon dir: %w", err)
			}
			dir = filepath.Join(cache, "bean-agent", "mux")
		}
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", fmt.Errorf("create daemon dir %s: %w", dir, err)
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return "", err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return "", fmt.Errorf("daemon dir %s must be a real directory", dir)
	}
	_ = os.Chmod(dir, 0700)
	return dir, nil
}

func daemonSocketPath(name string) (string, error) {
	if err := ValidDaemonName(name); err != nil {
		return "", err
	}
	dir, err := DefaultDaemonDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, name+".sock"), nil
}

func verifyPeerUID(conn *net.UnixConn) error {
	raw, err := conn.SyscallConn()
	if err != nil {
		return err
	}
	var cred *unix.Ucred
	var ctlErr error
	if err := raw.Control(func(fd uintptr) {
		cred, ctlErr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	}); err != nil {
		return err
	}
	if ctlErr != nil {
		return ctlErr
	}
	if int(cred.Uid) != os.Geteuid() {
		return errors.New("unix socket peer UID mismatch")
	}
	return nil
}

// DaemonOptions configures a persistent background bean mux daemon.
type DaemonOptions struct {
	Name          string
	Dir           string
	HarnessesPath string
	MainCmd       string
	Workers       []rawWorkerSpec
}

type attachedConn struct {
	conn *net.UnixConn
	mu   sync.Mutex
}

func (c *attachedConn) send(typ byte, payload []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	_ = c.conn.SetWriteDeadline(time.Now().Add(3 * time.Second))
	return WriteFrame(c.conn, typ, payload)
}

func (c *attachedConn) close() {
	_ = c.conn.Close()
}

// MuxDaemon hosts a persistent muxApp in the background so desktop and mobile
// SSH clients can attach, detach, and seamlessly hand off the same live sessions.
type MuxDaemon struct {
	name      string
	sockPath  string
	startedAt time.Time
	app       *muxApp
	listener  *net.UnixListener

	clientMu     sync.Mutex
	activeClient *attachedConn

	stopOnce sync.Once
	stopCh   chan struct{}
	doneCh   chan struct{}
}

// StartDaemon starts a persistent mux daemon listening on a private Unix socket.
func StartDaemon(opts DaemonOptions) (*MuxDaemon, error) {
	dir := opts.Dir
	if dir == "" {
		var err error
		dir, err = os.Getwd()
		if err != nil {
			return nil, err
		}
	}
	name := strings.TrimSpace(opts.Name)
	if name == "" {
		name = sanitizeDaemonName(filepath.Base(dir))
	}
	sockPath, err := daemonSocketPath(name)
	if err != nil {
		return nil, err
	}

	// Refuse to overwrite an active daemon; clean up stale socket files.
	if _, statErr := os.Lstat(sockPath); statErr == nil {
		if _, queryErr := queryDaemonInfo(sockPath); queryErr == nil {
			return nil, fmt.Errorf("bean mux session %q is already running (use `bean mux attach %s`)", name, name)
		}
		if rmErr := os.Remove(sockPath); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			return nil, fmt.Errorf("remove stale socket %s: %w", sockPath, rmErr)
		}
	}

	registry, err := LoadHarnessRegistry(opts.HarnessesPath)
	if err != nil {
		return nil, err
	}
	workers := make([]workerSpec, 0, len(opts.Workers))
	for _, rw := range opts.Workers {
		_, argv, env, resolveErr := registry.Resolve(rw.spec, exec.LookPath)
		if resolveErr != nil {
			return nil, fmt.Errorf("--worker %s: %w", rw.name, resolveErr)
		}
		workers = append(workers, workerSpec{name: rw.name, argv: argv, env: env})
	}

	projectName := filepath.Base(dir)
	var projectID string
	_, binding, bindingErr := project.ReadRepositoryBinding(context.Background(), dir)
	if bindingErr == nil {
		projectID = binding.ProjectID
		if strings.TrimSpace(binding.Name) != "" {
			projectName = binding.Name
		}
	}
	discovered := DiscoverCLIsWithRegistry(registry)
	var mainArgv, mainEnv []string
	var mainLabel string
	var mainProfileID string
	if strings.TrimSpace(opts.MainCmd) != "" {
		var resolveErr error
		mainLabel, mainArgv, mainEnv, resolveErr = registry.Resolve(opts.MainCmd, exec.LookPath)
		if resolveErr != nil {
			return nil, fmt.Errorf("--main: %w", resolveErr)
		}
		if tokens := splitHarnessCommand(opts.MainCmd); len(tokens) > 0 {
			if p, ok := registry.Lookup(tokens[0]); ok {
				mainProfileID = p.ID
			}
		}
	} else {
		mainArgv = append([]string{discovered[0].Path}, discovered[0].Args...)
		mainEnv = discovered[0].Env
		mainLabel = discovered[0].Label
		mainProfileID = discovered[0].ID
	}

	app := &muxApp{
		dir:           dir,
		project:       projectName,
		projectID:     projectID,
		branch:        gitBranch(dir),
		registry:      registry,
		discovered:    discovered,
		backend:       NewMemoryDispatchBackend(),
		localDispatch: errors.Is(bindingErr, domain.Missing),
		daemonMode:    true,
		rows:          24,
		cols:          80,
		focus:         focusTerminal,
		mainProfileID: mainProfileID,
		redrawCh:      make(chan struct{}, 1),
	}
	app.initLocalIdentity()
	app.startRemoteStatusPolling()
	app.startBrainStartupSync()
	app.mu.Lock()
	app.acquireInitialDirLockLocked()
	app.mu.Unlock()
	if app.localDispatch {
		bridge, err := StartBridgeServerWithCallbacks(app.backend, app.triggerRedraw, app.deliverCommentToSession)
		if err != nil {
			return nil, fmt.Errorf("start dispatch bridge: %w", err)
		}
		app.bridge = bridge
	}

	_, _, _, paneRows, paneCols := app.paneGeometry()
	baseEnv := app.baseSessionEnv()
	mainSessionEnv := append(append([]string(nil), mainEnv...), baseEnv...)
	mainArgv = app.injectBrainPrompt(mainArgv)
	mainSess, err := StartSessionWithEnv("main", "main ("+mainLabel+")", "main", app.dir, mainArgv, mainSessionEnv, paneRows, paneCols, app.triggerRedraw)
	if err != nil {
		if app.bridge != nil {
			app.bridge.Close()
		}
		return nil, err
	}
	app.sessions = append(app.sessions, mainSess)
	for _, w := range workers {
		app.nextWorker++
		id := fmt.Sprintf("w-%d", app.nextWorker)
		workerEnv := append(append([]string(nil), w.env...), baseEnv...)
		ws, err := StartSessionWithEnv(id, w.name, "worker", app.dir, w.argv, workerEnv, paneRows, paneCols, app.triggerRedraw)
		if err != nil {
			app.closeAll()
			if app.bridge != nil {
				app.bridge.Close()
			}
			return nil, err
		}
		app.sessions = append(app.sessions, ws)
	}

	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: sockPath, Net: "unix"})
	if err != nil {
		app.closeAll()
		if app.bridge != nil {
			app.bridge.Close()
		}
		return nil, fmt.Errorf("listen %s: %w", sockPath, err)
	}
	if err := os.Chmod(sockPath, 0600); err != nil {
		_ = listener.Close()
		_ = os.Remove(sockPath)
		app.closeAll()
		if app.bridge != nil {
			app.bridge.Close()
		}
		return nil, err
	}

	d := &MuxDaemon{
		name:      name,
		sockPath:  sockPath,
		startedAt: time.Now(),
		app:       app,
		listener:  listener,
		stopCh:    make(chan struct{}),
		doneCh:    make(chan struct{}),
	}
	go d.serve()
	return d, nil
}

func sanitizeDaemonName(raw string) string {
	var b strings.Builder
	for _, r := range raw {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else if b.Len() > 0 {
			b.WriteByte('-')
		}
		if b.Len() >= 32 {
			break
		}
	}
	s := strings.Trim(b.String(), "-_")
	if s == "" {
		return "default"
	}
	return s
}

func (d *MuxDaemon) SocketPath() string { return d.sockPath }

func (d *MuxDaemon) Info() DaemonInfo {
	d.app.mu.Lock()
	sessCount := len(d.app.sessions)
	d.app.mu.Unlock()
	d.clientMu.Lock()
	attached := d.activeClient != nil
	d.clientMu.Unlock()
	return DaemonInfo{
		Name:      d.name,
		PID:       os.Getpid(),
		Dir:       d.app.dir,
		Project:   d.app.project,
		Socket:    d.sockPath,
		Sessions:  sessCount,
		Attached:  attached,
		StartedAt: d.startedAt,
	}
}

func (d *MuxDaemon) Close() {
	d.stopOnce.Do(func() {
		close(d.stopCh)
		_ = d.listener.Close()
	})
	<-d.doneCh
}

func (d *MuxDaemon) Wait() {
	<-d.doneCh
}

func (d *MuxDaemon) serve() {
	defer close(d.doneCh)
	defer func() {
		d.clientMu.Lock()
		if d.activeClient != nil {
			_ = d.activeClient.send(frameClosed, []byte("bean mux daemon stopped"))
			d.activeClient.close()
			d.activeClient = nil
		}
		d.clientMu.Unlock()
		_ = d.listener.Close()
		_ = os.Remove(d.sockPath)
		d.app.closeAll()
		if d.app.bridge != nil {
			d.app.bridge.Close()
		}
	}()

	// Render pusher goroutine: pushes frames to whichever client is currently attached.
	go func() {
		ticker := time.NewTicker(250 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-d.stopCh:
				return
			case <-d.app.redrawCh:
				d.pushRender()
			case <-ticker.C:
				d.pushRender()
			}
		}
	}()

	for {
		conn, err := d.listener.AcceptUnix()
		if err != nil {
			select {
			case <-d.stopCh:
				return
			default:
				continue
			}
		}
		go d.handleConn(conn)
	}
}

func (d *MuxDaemon) pushRender() {
	d.clientMu.Lock()
	client := d.activeClient
	d.clientMu.Unlock()
	if client == nil {
		return
	}
	frame := d.app.renderFrame()
	if err := client.send(frameRender, []byte(frame)); err != nil {
		d.detachClient(client, "")
	}
}

func (d *MuxDaemon) attachClient(c *attachedConn, rows, cols int) {
	d.clientMu.Lock()
	prev := d.activeClient
	d.activeClient = c
	d.clientMu.Unlock()

	if prev != nil && prev != c {
		_ = prev.send(frameDetached, []byte("detached: another client attached"))
		prev.close()
	}

	d.app.mu.Lock()
	d.app.rows, d.app.cols = rows, cols
	d.app.quitArmed = 0
	d.app.resizeAllLocked()
	d.app.mu.Unlock()
	d.pushRender()
}

func (d *MuxDaemon) detachClient(c *attachedConn, reason string) {
	d.clientMu.Lock()
	wasActive := d.activeClient == c
	if wasActive {
		d.activeClient = nil
	}
	d.clientMu.Unlock()
	if wasActive {
		d.app.mu.Lock()
		d.app.quitArmed = 0
		d.app.mu.Unlock()
	}
	if reason != "" {
		_ = c.send(frameDetached, []byte(reason))
	}
	c.close()
}

func (d *MuxDaemon) handleConn(conn *net.UnixConn) {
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
		raw, _ := json.Marshal(d.Info())
		_ = WriteFrame(conn, frameStatusResp, raw)
		_ = conn.Close()
		return
	case frameStop:
		_ = WriteFrame(conn, frameClosed, []byte("stopping"))
		_ = conn.Close()
		d.stopOnce.Do(func() {
			close(d.stopCh)
			_ = d.listener.Close()
		})
		return
	case frameHello:
		rows, cols, ok := DecodeWinsize(payload)
		if !ok {
			_ = conn.Close()
			return
		}
		client := &attachedConn{conn: conn}
		d.attachClient(client, rows, cols)
		defer d.detachClient(client, "")

		for {
			t, data, readErr := ReadFrame(conn)
			if readErr != nil {
				return
			}
			switch t {
			case frameDetach:
				d.detachClient(client, "detached")
				return
			case frameResize:
				if r, c, ok := DecodeWinsize(data); ok {
					d.app.mu.Lock()
					d.app.rows, d.app.cols = r, c
					d.app.resizeAllLocked()
					d.app.mu.Unlock()
					d.pushRender()
				}
			case frameInput:
				if len(data) == 0 {
					continue
				}
				quit := d.app.handleInput(data)
				if req := d.app.takePendingSSH(); req != nil {
					if raw, marshalErr := json.Marshal(req); marshalErr == nil {
						d.clientMu.Lock()
						active := d.activeClient
						d.clientMu.Unlock()
						if active != nil {
							_ = active.send(frameSSH, raw)
						}
					}
				}
				d.app.mu.Lock()
				wantDetach := d.app.detachRequested
				d.app.detachRequested = false
				d.app.mu.Unlock()
				if wantDetach {
					d.detachClient(client, "detached (background sessions kept running)")
					return
				}
				if quit {
					d.stopOnce.Do(func() {
						close(d.stopCh)
						_ = d.listener.Close()
					})
					return
				}
				d.pushRender()
			default:
				// Reject unexpected frame type by closing only this client connection.
				return
			}
		}
	default:
		_ = conn.Close()
	}
}

func queryDaemonInfo(sockPath string) (DaemonInfo, error) {
	conn, err := net.DialTimeout("unix", sockPath, 1500*time.Millisecond)
	if err != nil {
		return DaemonInfo{}, err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
	if err := WriteFrame(conn, frameStatusReq, nil); err != nil {
		return DaemonInfo{}, err
	}
	typ, payload, err := ReadFrame(conn)
	if err != nil || typ != frameStatusResp {
		return DaemonInfo{}, errors.New("invalid status response")
	}
	var info DaemonInfo
	if err := json.Unmarshal(payload, &info); err != nil {
		return DaemonInfo{}, err
	}
	return info, nil
}

// ListDaemons discovers all live persistent bean mux daemons for the current user.
func ListDaemons() ([]DaemonInfo, error) {
	dir, err := DefaultDaemonDir()
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []DaemonInfo
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".sock") {
			continue
		}
		sockPath := filepath.Join(dir, entry.Name())
		info, err := queryDaemonInfo(sockPath)
		if err != nil {
			continue
		}
		out = append(out, info)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// StopDaemon gracefully shuts down the named persistent mux daemon.
func StopDaemon(name string) error {
	sockPath, err := daemonSocketPath(name)
	if err != nil {
		return err
	}
	conn, err := net.DialTimeout("unix", sockPath, 2*time.Second)
	if err != nil {
		return fmt.Errorf("mux session %q is not running: %w", name, err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	if err := WriteFrame(conn, frameStop, nil); err != nil {
		return err
	}
	_, _, _ = ReadFrame(conn)
	return nil
}

func resolveAttachSocket(name string) (string, error) {
	if strings.TrimSpace(name) != "" {
		sockPath, err := daemonSocketPath(name)
		if err != nil {
			return "", err
		}
		if _, err := queryDaemonInfo(sockPath); err != nil {
			return "", fmt.Errorf("mux session %q is not running", name)
		}
		return sockPath, nil
	}
	active, err := ListDaemons()
	if err != nil {
		return "", err
	}
	switch len(active) {
	case 0:
		return "", errors.New("no active bean mux sessions (start one with `bean mux daemon`)")
	case 1:
		return active[0].Socket, nil
	default:
		names := make([]string, len(active))
		for i, a := range active {
			names[i] = a.Name
		}
		return "", fmt.Errorf("multiple active bean mux sessions (%s); specify one: `bean mux attach NAME`", strings.Join(names, ", "))
	}
}

// AttachDaemon connects an interactive terminal (desktop or mobile SSH) to a running daemon.
func AttachDaemon(name string, in, out *os.File) error {
	if in == nil || out == nil || !term.IsTerminal(int(in.Fd())) || !term.IsTerminal(int(out.Fd())) {
		return errors.New("bean mux attach requires an interactive terminal")
	}
	sockPath, err := resolveAttachSocket(name)
	if err != nil {
		return err
	}
	return attachSocket(sockPath, in, out, true)
}

func sshTakeoverArgv(host, session string) []string {
	return []string{"-t", host, "bean-worker", "attach", session}
}

// runSSHTakeoverCommand is replaceable in tests; production always invokes the
// fixed ssh argv with no shell expansion.
var runSSHTakeoverCommand = func(host, session string, in, out *os.File) error {
	cmd := exec.Command("ssh", sshTakeoverArgv(host, session)...)
	cmd.Stdin = in
	cmd.Stdout = out
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

func runSSHTakeover(req SSHAttachRequest, in, out *os.File) error {
	if !req.Validate() {
		return errors.New("invalid SSH attach request")
	}
	return runSSHTakeoverCommand(req.Host, req.Session, in, out)
}

// attachSocket speaks the bounded mux attach frame protocol over a Unix
// socket. When allowSSH is set a daemon may ask the client to temporarily
// leave raw mode and run a fixed ssh takeover, then resume the TUI.
func attachSocket(sockPath string, in, out *os.File, allowSSH bool) error {
	if in == nil || out == nil || !term.IsTerminal(int(in.Fd())) || !term.IsTerminal(int(out.Fd())) {
		return errors.New("attach requires an interactive terminal")
	}
	conn, err := net.DialTimeout("unix", sockPath, 2*time.Second)
	if err != nil {
		return fmt.Errorf("connect to mux session: %w", err)
	}
	defer conn.Close()

	fd := int(in.Fd())
	cols, rows, err := term.GetSize(int(out.Fd()))
	if err != nil || cols <= 0 || rows <= 0 {
		cols, rows = 80, 24
	}
	if err := WriteFrame(conn, frameHello, EncodeWinsize(rows, cols)); err != nil {
		return err
	}

	oldState, err := term.MakeRaw(fd)
	if err != nil {
		return err
	}
	var notice string
	restored := false
	restoreTerminal := func() {
		if restored {
			return
		}
		_, _ = io.WriteString(out, "\x1b[?1006l\x1b[?1000l\x1b[?25h\x1b[0m\x1b[?1049l")
		_ = term.Restore(fd, oldState)
		restored = true
	}
	defer func() {
		restoreTerminal()
		if notice != "" {
			_, _ = fmt.Fprintln(out, notice)
		}
	}()
	enterTerminal := func() error {
		state, rawErr := term.MakeRaw(fd)
		if rawErr != nil {
			return rawErr
		}
		oldState = state
		restored = false
		_, _ = io.WriteString(out, "\x1b[?1049h\x1b[2J\x1b[?1000h\x1b[?1006h")
		return nil
	}
	if err := enterTerminal(); err != nil {
		return err
	}

	var writeMu sync.Mutex
	sendFrame := func(typ byte, payload []byte) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		return WriteFrame(conn, typ, payload)
	}

	stopCh := make(chan struct{})
	defer close(stopCh)

	// Forward SIGWINCH resizes (e.g. mobile portrait/landscape rotation or window resize).
	winch := make(chan os.Signal, 2)
	signal.Notify(winch, syscall.SIGWINCH)
	defer signal.Stop(winch)
	go func() {
		for {
			select {
			case <-stopCh:
				return
			case <-winch:
				if c, r, err := term.GetSize(int(out.Fd())); err == nil && c > 0 && r > 0 {
					_ = sendFrame(frameResize, EncodeWinsize(r, c))
				}
			}
		}
	}()

	// Forward keyboard input (pausable while a remote SSH takeover owns stdin).
	pump := newInputPump(in)
	defer pump.Close()
	go pump.Run(func(data []byte) {
		_ = sendFrame(frameInput, data)
	}, func() {
		_ = sendFrame(frameDetach, nil)
	})

	for {
		typ, payload, readErr := ReadFrame(conn)
		if readErr != nil {
			return nil
		}
		switch typ {
		case frameRender:
			if restored {
				// A takeover is active; stale frames are ignored.
				continue
			}
			_, _ = out.Write(payload)
		case frameSSH:
			if !allowSSH {
				notice = "unexpected SSH takeover frame"
				return nil
			}
			var req SSHAttachRequest
			if json.Unmarshal(payload, &req) != nil || !req.Validate() {
				notice = "invalid SSH takeover request"
				return nil
			}
			pump.Pause()
			restoreTerminal()
			runErr := runSSHTakeover(req, in, out)
			if runErr != nil {
				_, _ = fmt.Fprintln(out, "SSH attach failed:", runErr)
			}
			if reErr := enterTerminal(); reErr != nil {
				notice = "could not restore terminal after SSH attach"
				return nil
			}
			// Ask the peer to repaint the live screen after returning.
			if c, r, sizeErr := term.GetSize(int(out.Fd())); sizeErr == nil && c > 0 && r > 0 {
				_ = sendFrame(frameResize, EncodeWinsize(r, c))
			}
			pump.Resume()
		case frameDetached:
			notice = strings.TrimSpace(string(payload))
			return nil
		case frameClosed:
			notice = strings.TrimSpace(string(payload))
			return nil
		}
	}
}

// DaemonClient is a programmatic client for attaching to a MuxDaemon in tests.
type DaemonClient struct {
	conn net.Conn
	mu   sync.Mutex
}

// DialDaemonClient connects to a MuxDaemon socket with the given terminal geometry.
func DialDaemonClient(sockPath string, rows, cols int) (*DaemonClient, error) {
	conn, err := net.DialTimeout("unix", sockPath, 2*time.Second)
	if err != nil {
		return nil, err
	}
	if err := WriteFrame(conn, frameHello, EncodeWinsize(rows, cols)); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return &DaemonClient{conn: conn}, nil
}

func (c *DaemonClient) SendInput(data []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return WriteFrame(c.conn, frameInput, data)
}

func (c *DaemonClient) Resize(rows, cols int) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return WriteFrame(c.conn, frameResize, EncodeWinsize(rows, cols))
}

func (c *DaemonClient) Detach() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return WriteFrame(c.conn, frameDetach, nil)
}

func (c *DaemonClient) ReadFrame(timeout time.Duration) (byte, []byte, error) {
	_ = c.conn.SetReadDeadline(time.Now().Add(timeout))
	return ReadFrame(c.conn)
}

func (c *DaemonClient) Close() error {
	return c.conn.Close()
}
