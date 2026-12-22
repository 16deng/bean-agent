package mux

import (
	"bytes"
	"encoding/binary"
	"strings"
	"testing"
)

func TestAttachFrameRoundTripAndLimits(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteFrame(&buf, frameInput, []byte("hello")); err != nil {
		t.Fatalf("WriteFrame: %v", err)
	}
	typ, payload, err := ReadFrame(&buf)
	if err != nil || typ != frameInput || string(payload) != "hello" {
		t.Fatalf("ReadFrame mismatch: typ=%d payload=%q err=%v", typ, payload, err)
	}

	// Empty payload round trip.
	buf.Reset()
	if err := WriteFrame(&buf, frameDetach, nil); err != nil {
		t.Fatal(err)
	}
	typ, payload, err = ReadFrame(&buf)
	if err != nil || typ != frameDetach || len(payload) != 0 {
		t.Fatalf("empty frame mismatch: typ=%d payload=%q err=%v", typ, payload, err)
	}

	// Oversized frame header must be rejected before allocation.
	var badHdr [5]byte
	badHdr[0] = frameRender
	binary.BigEndian.PutUint32(badHdr[1:], maxAttachFrameBytes+1)
	if _, _, err := ReadFrame(bytes.NewReader(badHdr[:])); err == nil {
		t.Fatal("expected oversized frame to be rejected")
	}

	// Winsize encode/decode bounds.
	ws := EncodeWinsize(24, 42)
	r, c, ok := DecodeWinsize(ws)
	if !ok || r != 24 || c != 42 {
		t.Fatalf("DecodeWinsize: r=%d c=%d ok=%v", r, c, ok)
	}
	for _, bad := range [][]byte{nil, {0, 1}, {0, 0, 0, 80}, {0, 24, 0, 0}, {0x02, 0x00, 0, 80}} {
		if _, _, ok := DecodeWinsize(bad); ok {
			t.Fatalf("expected invalid winsize %v to be rejected", bad)
		}
	}
}

func TestValidDaemonNameAndFormatList(t *testing.T) {
	for _, good := range []string{"bean-agent", "my_proj.1", "A0"} {
		if err := ValidDaemonName(good); err != nil {
			t.Fatalf("expected %q valid, got %v", good, err)
		}
	}
	for _, bad := range []string{"", ".", "..", "a..b", "a/b", "-lead", "has space", "bad\x00name", strings.Repeat("a", 49)} {
		if err := ValidDaemonName(bad); err == nil {
			t.Fatalf("expected %q to be rejected", bad)
		}
	}
	if got := FormatDaemonList(nil); !strings.Contains(got, "no active") {
		t.Fatalf("unexpected empty list output: %q", got)
	}
	list := FormatDaemonList([]DaemonInfo{{Name: "proj", PID: 1234, Dir: "/repo", Project: "demo", Sessions: 2, Attached: true}})
	if !strings.Contains(list, "proj") || !strings.Contains(list, "attached") || !strings.Contains(list, "sessions=2") {
		t.Fatalf("unexpected formatted list: %q", list)
	}
}

func TestSSHAttachRequestValidation(t *testing.T) {
	good := SSHAttachRequest{Host: "alice@worker-01.example.com", Session: "pty_" + strings.Repeat("a", 24)}
	if !good.Validate() {
		t.Fatal("valid SSH attach request rejected")
	}
	for _, req := range []SSHAttachRequest{
		{Host: "-oProxyCommand=sh", Session: good.Session},
		{Host: "host extra", Session: good.Session},
		{Host: "host", Session: "../bad"},
		{Host: "host", Session: ""},
		{Host: "host", Session: "bad session"},
		{Host: "", Session: good.Session},
	} {
		if req.Validate() {
			t.Fatalf("invalid SSH attach request accepted: %+v", req)
		}
	}
	if ValidAttachSession("bad..name") || ValidAttachSession("-lead") || !ValidAttachSession("pty_abc") {
		t.Fatal("attach session validation failed")
	}
}
