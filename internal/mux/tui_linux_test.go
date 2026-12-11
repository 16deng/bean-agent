package mux

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/16deng/bean-agent/internal/terminal"
)

func TestMuxPTYChild(t *testing.T) {
	if os.Getenv("BEAN_TEST_MUX_CHILD") != "1" {
		return
	}
	const script = `stty -echo
test -t 0 && test -t 1 && test -t 2 || exit 6
printf '\033]7501;state=blocked:kind=permission\007'
printf 'FIRST-SIZE-%s\n' "$(stty size)"
(
	while [ ! -f release ]; do sleep .02; done
	printf 'FIRST-BACKGROUND\n'
) &
while IFS= read -r word; do
	case "$word" in
		measure) printf 'FIRST-RESIZED-%s\n' "$(stty size)" ;;
		stop) printf 'FIRST-FINAL\n'; exit 7 ;;
		*) printf 'FIRST-INPUT-%s\n' "$word" ;;
	esac
done`
	if err := Command([]string{"--", "/bin/sh", "-c", script}, os.Stdin, os.Stdout); err != nil {
		t.Fatal(err)
	}
}

func TestMuxKeepsTwoRealTerminals(t *testing.T) {
	dir := t.TempDir()
	if result, err := exec.Command("git", "-C", dir, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, result)
	}
	master, slave, err := terminal.OpenPTY(16, 72)
	if err != nil {
		t.Fatal(err)
	}
	defer master.Close()
	child := exec.Command(os.Args[0], "-test.run=^TestMuxPTYChild$")
	child.Env = append(os.Environ(), "BEAN_TEST_MUX_CHILD=1", "SHELL=/bin/sh")
	child.Dir = dir
	child.Stdin, child.Stdout, child.Stderr = slave, slave, slave
	child.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
	err = child.Start()
	_ = slave.Close()
	if err != nil {
		t.Fatal(err)
	}
	defer child.Process.Kill()
	done := make(chan error, 1)
	go func() { done <- child.Wait() }()
	var seen terminalLog
	go func() { _, _ = io.Copy(&seen, master) }()
	send := func(text string) {
		t.Helper()
		if _, err := io.WriteString(master, text); err != nil {
			t.Fatal(err)
		}
	}

	seen.await(t, "FIRST-SIZE-16 47")
	seen.await(t, "需介入")
	send("\x07n\r")
	send("stty -echo; printf 'SECOND-%s\\n' READY\r")
	seen.await(t, "SECOND-READY")
	if err := os.WriteFile(filepath.Join(dir, "release"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := terminal.ResizePTY(master, 20, 100); err != nil {
		t.Fatal(err)
	}
	send("\x07\x1b[A\r")
	seen.await(t, "FIRST-BACKGROUND")
	send("measure\rq\r")
	seen.await(t, "FIRST-RESIZED-20 69")
	seen.await(t, "FIRST-INPUT-q")
	send("stop\r")
	seen.await(t, "FIRST-FINAL")
	seen.await(t, "退出 7")
	send("\x07x\r")
	send("printf 'SECOND-%s\\n' STILL-HERE\r")
	seen.await(t, "SECOND-STILL-HERE")
	send("\x07q")
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("mux did not quit")
	}
	seen.await(t, "\x1b[?1049l")
}

type terminalLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *terminalLog) Write(data []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(data)
}

func (l *terminalLog) await(t *testing.T, want string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		l.mu.Lock()
		contents := l.buf.String()
		l.mu.Unlock()
		if strings.Contains(contents, want) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("did not observe %q in terminal output: %q", want, contents)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
