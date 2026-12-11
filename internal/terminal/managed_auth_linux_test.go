package terminal

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"io"
	"net"
	"testing"
	"time"
)

func TestManagedTerminalVerifiesServiceBeforeOwnerProof(t *testing.T) {
	addr := &net.UnixAddr{Name: "@bean-proof-" + rand.Text(), Net: "unix"}
	listener, err := net.ListenUnix("unix", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	_ = listener.SetDeadline(time.Now().Add(3 * time.Second))
	type observed struct {
		data []byte
		err  error
	}
	result := make(chan observed, 1)
	go func() {
		conn, err := listener.AcceptUnix()
		if err != nil {
			result <- observed{err: err}
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
		challenge := make([]byte, sha256.Size)
		if _, err := io.ReadFull(conn, challenge); err != nil {
			result <- observed{err: err}
			return
		}
		// This fixed frame carries no valid service proof.
		if _, err := conn.Write(make([]byte, 2*sha256.Size)); err != nil {
			result <- observed{err: err}
			return
		}
		remaining, err := io.ReadAll(conn)
		result <- observed{data: append(challenge, remaining...), err: err}
	}()
	conn, err := net.DialUnix("unix", nil, addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	key := newManagedKey("fixed-synthetic-owner-for-terminal-proof")
	if err := verifyManagedPeer(conn, key, true); err == nil || err.Error() != "cannot verify managed terminal service" {
		t.Fatalf("invalid service proof should be rejected: %v", err)
	}
	_ = conn.Close()
	got := <-result
	if got.err != nil || len(got.data) != sha256.Size || bytes.Equal(got.data, key[:]) {
		t.Fatalf("expected only a public challenge, got %d bytes: %v", len(got.data), got.err)
	}
}
