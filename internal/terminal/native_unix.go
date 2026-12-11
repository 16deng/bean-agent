//go:build linux || darwin

package terminal

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const nativeHandshakeEnv = "BEAN_NATIVE_HANDSHAKE_FD"
const nativeHandshakeLine = "aw.native/1\n"

func NativeHandshake() error {
	const fd = 3
	if os.Getenv(nativeHandshakeEnv) != "3" {
		return errors.New("no configured native handshake")
	}
	var st unix.Stat_t
	flags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFL, 0)
	if err != nil || flags&unix.O_ACCMODE != unix.O_WRONLY || unix.Fstat(fd, &st) != nil || st.Mode&unix.S_IFMT != unix.S_IFIFO {
		return errors.New("native handshake requires a write-only FIFO on fd 3")
	}
	for {
		n, err := unix.Write(fd, []byte(nativeHandshakeLine))
		if err == unix.EINTR && n <= 0 {
			continue
		}
		if err != nil {
			return err
		}
		if n != len(nativeHandshakeLine) {
			return io.ErrShortWrite
		}
		return nil
	}
}

func nativeEnvironment() []string {
	return append(terminalEnvironment(), nativeHandshakeEnv+"=3")
}

func terminalEnvironment() []string {
	env := []string{"PATH=/usr/bin:/bin"}
	for _, name := range []string{"TERM", "COLORTERM", "NO_COLOR", "LANG", "LC_ALL", "LC_CTYPE", "LC_COLLATE", "LC_MESSAGES", "LC_MONETARY", "LC_NUMERIC", "LC_TIME", "TZ"} {
		if value, ok := os.LookupEnv(name); ok {
			env = append(env, name+"="+value)
		}
	}
	return env
}

// readNativeHandshake accepts only a complete LF-terminated line. It skips
// malformed lines without allocating a buffer proportional to their length.
func readNativeHandshake(r io.Reader) bool {
	var buf [4096]byte
	matched := 0
	for {
		n, err := r.Read(buf[:])
		for _, b := range buf[:n] {
			if b == '\n' {
				if matched == len(nativeHandshakeLine)-1 {
					return true
				}
				matched = 0
			} else if matched >= 0 && matched < len(nativeHandshakeLine)-1 && b == nativeHandshakeLine[matched] {
				matched++
			} else {
				matched = -1
			}
		}
		if err != nil {
			return false
		}
	}
}

// RunNative starts one child in the caller's foreground group. The observation
// callbacks run serially; neither controls the child's exit status.
func RunNative(argv []string, authorize func() error, ready func(int), exited func(int)) (int, error) {
	if err := requireForegroundTTY(); err != nil {
		return 0, errors.New("bean native-run requires a foreground terminal")
	}
	if err := authorize(); err != nil {
		return 0, err
	}
	r, w, err := os.Pipe()
	if err != nil {
		return 0, err
	}
	defer r.Close()
	child := exec.Command(argv[0], argv[1:]...)
	child.Stdin, child.Stdout, child.Stderr = os.Stdin, os.Stdout, os.Stderr
	child.Env = nativeEnvironment()
	child.ExtraFiles = []*os.File{w}

	// Catch rather than ignore these signals: the exec'd child retains normal
	// signal dispositions and receives terminal signals from the group itself.
	interrupt := make(chan os.Signal, 1)
	signal.Notify(interrupt, os.Interrupt, syscall.SIGQUIT)
	defer signal.Stop(interrupt)
	err = child.Start()
	_ = w.Close()
	if err != nil {
		return 0, fmt.Errorf("start native child: %w", err)
	}

	observed := make(chan struct{}, 1)
	readerDone := make(chan struct{})
	stopReading := make(chan struct{})
	go func() {
		defer close(readerDone)
		if readNativeHandshake(r) {
			observed <- struct{}{}
			// Keep reading until shutdown so duplicate writes do not get EPIPE
			// while the direct child is still running.
			var discard [4096]byte
			for {
				select {
				case <-stopReading:
					return
				default:
				}
				if _, err := r.Read(discard[:]); err != nil {
					return
				}
			}
		}
	}()
	waited := make(chan error, 1)
	go func() {
		err := child.Wait()
		close(stopReading)
		// Allow buffered bytes from a fast exit, but not an unbounded wait
		// for EOF from an inherited writer. Close also bounds active writers.
		timer := time.NewTimer(150 * time.Millisecond)
		defer timer.Stop()
		select {
		case <-readerDone:
		case <-timer.C:
			_ = r.Close()
			<-readerDone
		}
		_ = r.Close()
		waited <- err
	}()

	saw := false
	select {
	case <-observed:
		saw = true
		ready(child.Process.Pid)
		err = <-waited
	case err = <-waited:
		select {
		case <-observed:
			saw = true
			ready(child.Process.Pid)
		default:
		}
	}
	code := 0
	if err != nil {
		var status *exec.ExitError
		if !errors.As(err, &status) {
			return 0, fmt.Errorf("wait for native child: %w", err)
		}
		code = status.ExitCode()
		if w, ok := status.Sys().(syscall.WaitStatus); ok && w.Signaled() {
			code = 128 + int(w.Signal())
		}
	}
	if saw {
		exited(code)
	}
	return code, nil
}
