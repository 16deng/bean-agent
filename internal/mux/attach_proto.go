package mux

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"

	"github.com/16deng/bean-agent/internal/profile"
)

const (
	maxAttachFrameBytes = 4 << 20 // 4 MiB hard cap per frame

	frameHello      byte = 1 // client -> daemon: 4B winsize (rows u16, cols u16)
	frameInput      byte = 2 // client -> daemon: raw terminal input bytes
	frameResize     byte = 3 // client -> daemon: 4B winsize (rows u16, cols u16)
	frameDetach     byte = 4 // client -> daemon: explicit detach request
	frameRender     byte = 5 // daemon -> client: rendered ANSI screen frame
	frameDetached   byte = 6 // daemon -> client: detached notice text
	frameClosed     byte = 7 // daemon -> client: daemon shutting down text
	frameStop       byte = 8 // client -> daemon: stop daemon gracefully
	frameStatusReq  byte = 9 // client -> daemon: request live DaemonInfo JSON
	frameStatusResp byte = 10
	frameSSH        byte = 11 // daemon -> client: run ssh -t <host> bean-worker attach <session>
)

var daemonNamePattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,47}$`)
var attachSessionPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// ValidAttachSession accepts the bounded session names minted by the control
// plane for worker PTY takeover.
func ValidAttachSession(name string) bool {
	return attachSessionPattern.MatchString(name) && !strings.Contains(name, "..")
}

// SSHAttachRequest is the bounded payload for a one-key remote takeover. The
// client constructs the fixed `ssh -t HOST bean-worker attach SESSION` argv;
// no arbitrary remote command is accepted over the socket.
type SSHAttachRequest struct {
	Host    string `json:"host"`
	Session string `json:"session"`
}

// Validate enforces a safe SSH destination and bounded attach session name.
func (r SSHAttachRequest) Validate() bool {
	return profile.ValidSSHTarget(r.Host) && ValidAttachSession(r.Session)
}

// DaemonInfo describes one running persistent bean mux daemon.
type DaemonInfo struct {
	Name      string    `json:"name"`
	PID       int       `json:"pid"`
	Dir       string    `json:"dir"`
	Project   string    `json:"project"`
	Socket    string    `json:"socket"`
	Sessions  int       `json:"sessions"`
	Attached  bool      `json:"attached"`
	StartedAt time.Time `json:"started_at"`
}

// ValidDaemonName checks that a daemon session name is safe for socket filenames.
func ValidDaemonName(name string) error {
	if !daemonNamePattern.MatchString(name) || strings.Contains(name, "..") {
		return fmt.Errorf("invalid mux session name %q (use letters, digits, '.', '_', '-')", name)
	}
	return nil
}

// WriteFrame writes a length-prefixed binary protocol frame.
func WriteFrame(w io.Writer, typ byte, payload []byte) error {
	if len(payload) > maxAttachFrameBytes {
		return fmt.Errorf("frame payload exceeds %d bytes", maxAttachFrameBytes)
	}
	var hdr [5]byte
	hdr[0] = typ
	binary.BigEndian.PutUint32(hdr[1:], uint32(len(payload)))
	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}
	if len(payload) > 0 {
		if _, err := w.Write(payload); err != nil {
			return err
		}
	}
	return nil
}

// ReadFrame reads a length-prefixed binary protocol frame, enforcing size limits.
func ReadFrame(r io.Reader) (byte, []byte, error) {
	var hdr [5]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return 0, nil, err
	}
	length := binary.BigEndian.Uint32(hdr[1:])
	if length > maxAttachFrameBytes {
		return 0, nil, errors.New("frame exceeds maximum allowed size")
	}
	if length == 0 {
		return hdr[0], nil, nil
	}
	payload := make([]byte, length)
	if _, err := io.ReadFull(r, payload); err != nil {
		return 0, nil, err
	}
	return hdr[0], payload, nil
}

// EncodeWinsize encodes terminal dimensions (rows, cols) into a 4-byte payload.
func EncodeWinsize(rows, cols int) []byte {
	if rows < 1 {
		rows = 24
	}
	if rows > 500 {
		rows = 500
	}
	if cols < 1 {
		cols = 80
	}
	if cols > 1000 {
		cols = 1000
	}
	var b [4]byte
	binary.BigEndian.PutUint16(b[0:2], uint16(rows))
	binary.BigEndian.PutUint16(b[2:4], uint16(cols))
	return b[:]
}

// DecodeWinsize decodes and bounds-checks terminal dimensions from a 4-byte payload.
func DecodeWinsize(payload []byte) (rows, cols int, ok bool) {
	if len(payload) != 4 {
		return 0, 0, false
	}
	r := int(binary.BigEndian.Uint16(payload[0:2]))
	c := int(binary.BigEndian.Uint16(payload[2:4]))
	if r < 1 || r > 500 || c < 1 || c > 1000 {
		return 0, 0, false
	}
	return r, c, true
}

// FormatDaemonList formats active daemons as a readable table for `bean mux ls`.
func FormatDaemonList(items []DaemonInfo) string {
	if len(items) == 0 {
		return "no active bean mux sessions\n"
	}
	var b strings.Builder
	for _, item := range items {
		state := "detached"
		if item.Attached {
			state = "attached"
		}
		fmt.Fprintf(&b, "%-16s pid=%-7d %-9s sessions=%-2d %s (%s)\n",
			item.Name, item.PID, state, item.Sessions, item.Project, item.Dir)
	}
	return b.String()
}
