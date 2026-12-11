package mux

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"syscall"
	"time"

	"github.com/16deng/bean-agent/internal/terminal"
	"golang.org/x/sys/unix"
)

type session struct {
	label  string
	screen *screen
	master *os.File
	child  *exec.Cmd
	done   chan struct{}

	mu       sync.Mutex
	activity time.Time
	exitCode *int
	inputMu  sync.Mutex
}

func startSession(dir string, argv []string, cols, rows int, notify func()) (*session, error) {
	master, slave, err := terminal.OpenPTY(uint16(rows), uint16(cols))
	if err != nil {
		return nil, fmt.Errorf("open terminal: %w", err)
	}
	child := exec.Command(argv[0], argv[1:]...)
	child.Dir = dir
	child.Env = append(os.Environ(), "TERM=xterm-256color", "COLORTERM=truecolor")
	child.Stdin, child.Stdout, child.Stderr = slave, slave, slave
	child.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0, Pdeathsig: unix.SIGKILL}

	s := &session{label: filepath.Base(argv[0]), master: master, child: child, done: make(chan struct{})}
	started := make(chan error, 1)
	go func() {
		// Pdeathsig watches the creator thread, so keep it alive until Wait.
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		err := child.Start()
		_ = slave.Close()
		if err != nil {
			_ = master.Close()
			started <- err
			return
		}
		s.screen = newScreen(cols, rows)
		drained := make(chan struct{})
		go s.readOutput(drained, notify)
		go s.replyToTerminalQueries()
		started <- nil
		s.wait(drained, notify)
	}()
	if err := <-started; err != nil {
		return nil, fmt.Errorf("start %s: %w", argv[0], err)
	}
	return s, nil
}

func (s *session) readOutput(drained chan<- struct{}, notify func()) {
	defer close(drained)
	defer s.screen.vt.Close()
	var buf [8192]byte
	for {
		n, err := s.master.Read(buf[:])
		if n > 0 {
			probe := s.screen.write(buf[:n])
			s.mu.Lock()
			s.activity = time.Now()
			s.mu.Unlock()
			notify()
			if probe {
				_ = s.writeInput([]byte(statusReply))
			}
		}
		if err != nil {
			return
		}
	}
}

func (s *session) replyToTerminalQueries() {
	var buf [1024]byte
	for {
		n, err := s.screen.vt.Read(buf[:])
		if n > 0 {
			_ = s.writeInput(buf[:n])
		}
		if err != nil {
			return
		}
	}
}

func (s *session) wait(drained <-chan struct{}, notify func()) {
	err := s.child.Wait()
	code := 0
	if err != nil {
		code = s.child.ProcessState.ExitCode()
		if status, ok := s.child.ProcessState.Sys().(syscall.WaitStatus); ok && status.Signaled() {
			code = 128 + int(status.Signal())
		}
	}
	// Preserve a short-lived program's last frame, while bounding waits for inherited slave handles.
	select {
	case <-drained:
	case <-time.After(150 * time.Millisecond):
	}
	_ = s.master.Close()
	<-drained
	s.mu.Lock()
	s.exitCode = &code
	s.mu.Unlock()
	close(s.done)
	notify()
}

func (s *session) writeInput(data []byte) error {
	s.inputMu.Lock()
	defer s.inputMu.Unlock()
	if err := s.master.SetWriteDeadline(time.Now().Add(250 * time.Millisecond)); err != nil {
		return err
	}
	_, err := s.master.Write(data)
	return err
}

func (s *session) resize(cols, rows int) {
	s.screen.resize(cols, rows)
	_ = terminal.ResizePTY(s.master, uint16(rows), uint16(cols))
}

func (s *session) close() {
	select {
	case <-s.done:
		return
	default:
	}
	_ = s.child.Process.Kill()
	_ = s.master.Close()
	<-s.done
}

func (s *session) displayState(now time.Time) (string, int) {
	s.mu.Lock()
	activity, exitCode := s.activity, s.exitCode
	s.mu.Unlock()
	if exitCode != nil {
		if *exitCode == 0 {
			return "已退出", 2
		}
		return fmt.Sprintf("退出 %d", *exitCode), 4
	}
	switch s.screen.status() {
	case "working":
		return "运行中", 3
	case "done":
		return "本轮完成", 2
	case "blocked", "error":
		return "需介入", 4
	case "idle":
		return "空闲", 1
	}
	if now.Sub(activity) < 2*time.Second {
		return "有输出", 3
	}
	return "无新输出", 1
}

func (s *session) send(data []byte) error {
	err := s.writeInput(data)
	if errors.Is(err, os.ErrClosed) || errors.Is(err, unix.EIO) {
		return nil
	}
	return err
}
