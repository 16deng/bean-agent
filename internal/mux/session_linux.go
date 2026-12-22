//go:build linux

package mux

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// Session represents one live PTY-backed terminal session (main agent or worker).
type Session struct {
	ID         string
	Name       string
	Role       string // "main" or "worker"
	Command    []string
	Dir        string
	Worktree   string
	PlanID     string
	BaseCommit string
	VT         *VT

	master   *os.File
	cmd      *exec.Cmd
	onChange func()

	mu         sync.Mutex
	lastOutput time.Time
	exited     bool
	exitCode   int
	closed     bool
	done       chan struct{}
}

// StartSession launches an arbitrary CLI or shell inside its own Linux PTY and VT buffer.
func StartSession(id, name, role, dir string, argv []string, rows, cols int, onChange func()) (*Session, error) {
	return StartSessionWithEnv(id, name, role, dir, argv, nil, rows, cols, onChange)
}

// StartSessionWithEnv launches a PTY session with additional environment variables.
func StartSessionWithEnv(id, name, role, dir string, argv []string, extraEnv []string, rows, cols int, onChange func()) (*Session, error) {
	if len(argv) == 0 || strings.TrimSpace(argv[0]) == "" {
		return nil, errors.New("session command is empty")
	}
	master, slave, err := openPTY(rows, cols)
	if err != nil {
		return nil, fmt.Errorf("open PTY: %w", err)
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = dir
	cmd.Env = append(sessionEnv(id, name, role), extraEnv...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Setsid:    true,
		Setctty:   true,
		Ctty:      0,
		Pdeathsig: syscall.SIGKILL,
	}

	s := &Session{
		ID:       id,
		Name:     name,
		Role:     role,
		Command:  append([]string(nil), argv...),
		Dir:      dir,
		VT:       NewVT(rows, cols),
		master:   master,
		cmd:      cmd,
		onChange: onChange,
		done:     make(chan struct{}),
	}

	started := make(chan error, 1)
	go func() {
		// Linux binds Pdeathsig to the OS thread that starts the child.
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		err := cmd.Start()
		_ = slave.Close()
		started <- err
		if err == nil {
			s.runLoop()
		}
	}()
	if err := <-started; err != nil {
		_ = master.Close()
		return nil, fmt.Errorf("start %s: %w", argv[0], err)
	}
	return s, nil
}

func (s *Session) runLoop() {
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		var buf [4096]byte
		for {
			n, err := s.master.Read(buf[:])
			if n > 0 {
				_, _ = s.VT.Write(buf[:n])
				s.mu.Lock()
				s.lastOutput = time.Now()
				s.mu.Unlock()
				if s.onChange != nil {
					s.onChange()
				}
			}
			if err != nil {
				return
			}
		}
	}()

	waitErr := s.cmd.Wait()
	timer := time.NewTimer(150 * time.Millisecond)
	select {
	case <-drained:
	case <-timer.C:
	}
	timer.Stop()
	_ = s.master.Close()
	<-drained

	code := 0
	if waitErr != nil {
		code = 1
		if s.cmd.ProcessState != nil {
			code = s.cmd.ProcessState.ExitCode()
			if status, ok := s.cmd.ProcessState.Sys().(syscall.WaitStatus); ok && status.Signaled() {
				code = 128 + int(status.Signal())
			}
		}
	}
	s.mu.Lock()
	s.exited = true
	s.exitCode = code
	s.mu.Unlock()
	close(s.done)
	if s.onChange != nil {
		s.onChange()
	}
}

func (s *Session) WriteInput(data []byte) error {
	s.mu.Lock()
	exited := s.exited || s.closed
	s.mu.Unlock()
	if exited {
		return os.ErrClosed
	}
	_, err := s.master.Write(data)
	return err
}

func (s *Session) Resize(rows, cols int) error {
	s.VT.Resize(rows, cols)
	s.mu.Lock()
	exited := s.exited || s.closed
	s.mu.Unlock()
	if exited {
		return nil
	}
	return setPTYSize(s.master, rows, cols)
}

// Status returns the Herdr-style semantic state ("working", "blocked", "done", "idle", "error", "exited")
// plus an optional short summary.
// Exited reports whether the session process has ended.
func (s *Session) Exited() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.exited
}

// ExitCode returns the session process exit code (valid once Exited is true).
func (s *Session) ExitCode() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.exitCode
}

func (s *Session) Status() (string, string) {
	s.mu.Lock()
	exited := s.exited
	code := s.exitCode
	last := s.lastOutput
	s.mu.Unlock()
	if exited {
		return "exited", fmt.Sprintf("exit %d", code)
	}
	title, oscState, oscSummary := s.VT.Meta()
	if oscState != "" {
		return oscState, oscSummary
	}
	if !last.IsZero() && time.Since(last) < 1500*time.Millisecond {
		return "working", title
	}
	return "idle", title
}

func (s *Session) Close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	exited := s.exited
	s.mu.Unlock()
	if !exited && s.cmd != nil && s.cmd.Process != nil {
		_ = syscall.Kill(-s.cmd.Process.Pid, syscall.SIGHUP)
		select {
		case <-s.done:
		case <-time.After(200 * time.Millisecond):
			_ = syscall.Kill(-s.cmd.Process.Pid, syscall.SIGKILL)
			<-s.done
		}
	}
	_ = s.master.Close()
}

func sessionEnv(id, name, role string) []string {
	env := os.Environ()
	filtered := make([]string, 0, len(env)+4)
	for _, kv := range env {
		key, _, _ := strings.Cut(kv, "=")
		switch key {
		case "TERM", muxSocketEnv, "BEAN_PROJECT_ID", "BEAN_TOKEN", "BEAN_OWNER_TOKEN", "BEAN_MAIN_TOKEN", "BEAN_WORKER_TOKEN",
			"BEAN_EXECUTOR_TOKEN", "BEAN_DEVICE_TICKET", "BEAN_DATABASE_URL", "BEAN_TEST_DATABASE_URL":
			continue
		}
		filtered = append(filtered, kv)
	}
	filtered = append(filtered,
		"TERM=xterm-256color",
		"BEAN_MUX=1",
		"BEAN_SESSION_ID="+id,
		"BEAN_SESSION_NAME="+name,
		"BEAN_SESSION_ROLE="+role,
	)
	return filtered
}

func openPTY(rows, cols int) (*os.File, *os.File, error) {
	fd, err := unix.Open("/dev/ptmx", unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	master := os.NewFile(uintptr(fd), "mux-pty-master")
	if err := unix.IoctlSetPointerInt(fd, unix.TIOCSPTLCK, 0); err != nil {
		_ = master.Close()
		return nil, nil, err
	}
	slaveFD, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), unix.TIOCGPTPEER, unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC)
	if errno != 0 {
		_ = master.Close()
		return nil, nil, errno
	}
	slave := os.NewFile(slaveFD, "mux-pty-slave")
	if err := setPTYSize(master, rows, cols); err != nil {
		_ = slave.Close()
		_ = master.Close()
		return nil, nil, err
	}
	return master, slave, nil
}

func setPTYSize(master *os.File, rows, cols int) error {
	ws := unix.Winsize{
		Row: uint16(max(1, rows)),
		Col: uint16(max(1, cols)),
	}
	raw, err := master.SyscallConn()
	if err != nil {
		return err
	}
	var ioctlErr error
	if err := raw.Control(func(fd uintptr) {
		_, _, errno := unix.Syscall(unix.SYS_IOCTL, fd, unix.TIOCSWINSZ, uintptr(unsafe.Pointer(&ws)))
		if errno != 0 {
			ioctlErr = errno
		}
	}); err != nil {
		return err
	}
	return ioctlErr
}

// DiscoveredCLI describes an agent CLI or shell found on PATH.
type DiscoveredCLI struct {
	ID    string
	Label string
	Path  string
	Args  []string
	Env   []string
}

// DiscoverCLIs scans PATH for known agent CLIs plus the user's default shell.
func DiscoverCLIs() []DiscoveredCLI {
	return DiscoverCLIsWithRegistry(NewHarnessRegistry())
}

// DiscoverCLIsWithRegistry scans PATH for all registered harnesses plus the user's default shell.
func DiscoverCLIsWithRegistry(reg *HarnessRegistry) []DiscoveredCLI {
	if reg == nil {
		reg = NewHarnessRegistry()
	}
	var found []DiscoveredCLI
	for _, item := range reg.Discover(exec.LookPath) {
		if !item.Installed {
			continue
		}
		var args []string
		args = append(args, item.Profile.Args...)
		if item.Profile.DefaultModel != "" && item.Profile.ModelFlag != "" {
			args = append(args, item.Profile.ModelFlag, item.Profile.DefaultModel)
		}
		found = append(found, DiscoveredCLI{
			ID:    item.Profile.ID,
			Label: item.Profile.DisplayLabel(),
			Path:  item.ResolvedPath,
			Args:  args,
			Env:   sortedEnvList(item.Profile.Env),
		})
	}
	shell := os.Getenv("SHELL")
	if shell == "" {
		shell = "/bin/sh"
	}
	found = append(found, DiscoveredCLI{ID: "shell", Label: filepath.Base(shell), Path: shell})
	return found
}
