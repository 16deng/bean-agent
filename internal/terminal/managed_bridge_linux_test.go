package terminal

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"io"
	"net"
	"os"
	"testing"
	"time"
)

func managedTestPair(t *testing.T) (*net.UnixConn, *net.UnixConn) {
	t.Helper()
	addr := &net.UnixAddr{Name: "@bean-bridge-test-" + rand.Text(), Net: "unix"}
	listener, err := net.ListenUnix("unix", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	deadline := time.Now().Add(3 * time.Second)
	_ = listener.SetDeadline(deadline)
	client, err := net.DialUnix("unix", nil, addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	server, err := listener.AcceptUnix()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Close() })
	_ = client.SetDeadline(deadline)
	_ = server.SetDeadline(deadline)
	return client, server
}

type managedInputProbe struct {
	io.Reader
	waitsForMore chan struct{}
	calls        int
}

func (r *managedInputProbe) Read(data []byte) (int, error) {
	r.calls++
	if r.calls == 2 {
		close(r.waitsForMore)
	}
	return r.Reader.Read(data)
}

func TestManagedTerminalDrainsTailAfterPTYInputCloses(t *testing.T) {
	client, server := managedTestPair(t)
	master, slave, err := openManagedPTY(managedRequest{Rows: 24, Cols: 80})
	if err != nil {
		t.Fatal(err)
	}
	_ = slave.Close()
	_ = master.Close()
	session := &managedSession{master: master, exiting: make(chan struct{}), done: make(chan struct{})}
	attachment := newManagedAttachment(server)
	probe := &managedInputProbe{Reader: server, waitsForMore: make(chan struct{})}
	bridgeDone := make(chan struct{})
	go func() {
		defer close(bridgeDone)
		session.bridge(probe, attachment)
	}()
	if _, err := client.Write([]byte("input already in flight\n")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-probe.waitsForMore:
	case <-bridgeDone:
		t.Fatal("closing the PTY input prematurely disconnected the frontend")
	case <-time.After(3 * time.Second):
		t.Fatal("terminal input loop did not process the pending bytes")
	}
	const tail = "last terminal output\n"
	attachment.output <- []byte(tail)
	code := 23
	session.exitCode = &code
	close(session.exiting)
	close(session.done)
	var actual bytes.Buffer
	got, err := copyManagedOutput(&actual, bufio.NewReader(client))
	if err != nil || got != code || actual.String() != tail {
		t.Fatalf("tail %q and exit code %d: %v", actual.String(), got, err)
	}
	<-bridgeDone
}

func TestManagedTerminalPrefersExitFrameAfterInputSendError(t *testing.T) {
	client, _ := managedTestPair(t)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	input, output := make(chan error), make(chan managedOutputResult)
	result := make(chan managedOutputResult, 1)
	go func() {
		code, err := waitManagedFrontend(ctx, client, output, input)
		if code == nil && err == nil {
			err = os.ErrClosed
		}
		value := managedOutputResult{err: err}
		if code != nil {
			value.code = *code
		}
		result <- value
	}()
	select {
	case input <- errTerminalSocketWrite:
	case <-ctx.Done():
		t.Fatal("frontend did not accept the input error")
	}
	select {
	case output <- managedOutputResult{code: 23}:
	case got := <-result:
		t.Fatalf("returned before the exit frame: %+v", got)
	case <-ctx.Done():
		t.Fatal("frontend stopped waiting for the exit frame")
	}
	if got := <-result; got.code != 23 || got.err != nil {
		t.Fatalf("exit result: %+v", got)
	}
}
