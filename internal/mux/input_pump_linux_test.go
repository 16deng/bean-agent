//go:build linux

package mux

import (
	"os"
	"testing"
	"time"
)

func TestInputPumpPauseResumeAndEOF(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	pump := newInputPump(r)
	got := make(chan string, 8)
	eof := make(chan struct{}, 1)
	go pump.Run(func(data []byte) { got <- string(data) }, func() { eof <- struct{}{} })
	defer pump.Close()

	if _, err := w.Write([]byte("a")); err != nil {
		t.Fatal(err)
	}
	select {
	case v := <-got:
		if v != "a" {
			t.Fatalf("got %q", v)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("pump did not forward initial input")
	}

	pump.Pause()
	if _, err := w.Write([]byte("b")); err != nil {
		t.Fatal(err)
	}
	select {
	case v := <-got:
		t.Fatalf("paused pump forwarded %q", v)
	case <-time.After(150 * time.Millisecond):
	}
	pump.Resume()
	select {
	case v := <-got:
		if v != "b" {
			t.Fatalf("got %q after resume", v)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("pump did not resume forwarding")
	}

	_ = w.Close()
	select {
	case <-eof:
	case <-time.After(2 * time.Second):
		t.Fatal("pump did not report EOF")
	}
}
