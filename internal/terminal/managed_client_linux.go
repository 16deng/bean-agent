//go:build linux

package terminal

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"syscall"
	"time"

	"golang.org/x/term"
)

const managedUsage = "usage: bean terminal start | attach [SESSION_ID] | status [SESSION_ID]"
const managedExitReadTimeout = 3 * time.Second

func ManagedTerminal(args []string) (int, error) {
	if len(args) == 0 || len(args) > 2 {
		return 0, errors.New(managedUsage)
	}
	req := managedRequest{Action: args[0]}
	if len(args) == 2 {
		req.ID = args[1]
	}
	attachCurrent := req.Action == "attach" && len(args) == 1
	switch req.Action {
	case "status":
	case "start", "attach":
		if len(args) == 2 && (req.Action == "start" || !validManagedID(req.ID)) {
			return 0, errors.New(managedUsage)
		}
		if err := requireForegroundTTY(); err != nil {
			return 0, errors.New("bean terminal requires a foreground terminal")
		}
		w, h, err := term.GetSize(int(os.Stdout.Fd()))
		if err != nil {
			return 0, fmt.Errorf("read terminal size: %w", err)
		}
		if w == 0 || h == 0 {
			w, h = 80, 24
		}
		req.Rows, req.Cols = uint16(h), uint16(w)
	default:
		return 0, errors.New(managedUsage)
	}
	if !attachCurrent && !req.valid() {
		return 0, errors.New(managedUsage)
	}
	addr, err := managedAddress(os.Getenv("BEAN_TERMINAL_SOCKET"))
	if err != nil {
		return 0, err
	}
	owner := os.Getenv("BEAN_TOKEN")
	if len(owner) < 32 {
		return 0, errors.New("set BEAN_TOKEN to the project's owner credential")
	}
	key := newManagedKey(owner)
	if attachCurrent {
		statusConn, _, current, err := callManaged(addr, key, managedRequest{Action: "status"})
		if err != nil {
			return 0, err
		}
		_ = statusConn.Close()
		// Bind the second, authenticated request to the session we looked up.
		req.ID = current.ID
	}
	conn, reader, reply, err := callManaged(addr, key, req)
	if err != nil {
		return 0, err
	}
	defer conn.Close()
	if req.Action == "status" {
		return 0, json.NewEncoder(os.Stdout).Encode(reply)
	}
	if reply.ExitCode == nil {
		fmt.Fprintf(os.Stderr, "managed terminal %s pid %d (Ctrl-] to detach)\n", reply.ID, reply.PID)
		code, err := managedFrontend(conn, reader)
		if err != nil {
			return 0, fmt.Errorf("managed terminal %s: %w", reply.ID, err)
		}
		if code == nil {
			return 0, nil
		}
		reply.ExitCode = code
	}
	fmt.Fprintf(os.Stderr, "managed terminal %s pid %d exited %d\n", reply.ID, reply.PID, *reply.ExitCode)
	return *reply.ExitCode, nil
}

func callManaged(addr *net.UnixAddr, key managedKey, req managedRequest) (*net.UnixConn, *bufio.Reader, managedReply, error) {
	socket, err := net.DialTimeout("unix", addr.Name, managedHandshakeTimeout)
	if err != nil {
		return nil, nil, managedReply{}, fmt.Errorf("connect to managed terminal: %w", err)
	}
	conn := socket.(*net.UnixConn)
	ok := false
	defer func() {
		if !ok {
			_ = conn.Close()
		}
	}()
	_ = conn.SetDeadline(time.Now().Add(managedHandshakeTimeout))
	if err := verifyManagedPeer(conn, key, true); err != nil {
		return nil, nil, managedReply{}, fmt.Errorf("managed terminal owner authority not confirmed: %w", err)
	}
	if err := json.NewEncoder(conn).Encode(req); err != nil {
		return nil, nil, managedReply{}, err
	}
	reader := bufio.NewReaderSize(conn, 512)
	var reply managedReply
	if err := readManagedJSON(reader, &reply); err != nil {
		return nil, nil, managedReply{}, fmt.Errorf("read managed terminal status: %w", err)
	}
	if reply.Error != "" {
		return nil, nil, managedReply{}, errors.New(reply.Error)
	}
	if !validManagedID(reply.ID) || reply.PID <= 0 || (req.ID != "" && reply.ID != req.ID) ||
		(reply.ExitCode != nil && (*reply.ExitCode < 0 || *reply.ExitCode > 255)) ||
		(req.Action != "status" && reply.ExitCode == nil && !reply.Attached) {
		return nil, nil, managedReply{}, errors.New("unexpected managed terminal status")
	}
	_ = conn.SetDeadline(time.Time{})
	ok = true
	return conn, reader, reply, nil
}

var errDetachTerminal = errors.New("detach managed terminal")
var errTerminalSocketWrite = errors.New("write managed terminal input")

type managedOutputResult struct {
	code int
	err  error
}

func managedFrontend(conn *net.UnixConn, reader *bufio.Reader) (*int, error) {
	// Open a separate file description so cancellation never changes the
	// original terminal's file flags or leaves a blocked input read behind.
	input, err := os.OpenFile("/dev/tty", os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOCTTY, 0)
	if err != nil {
		return nil, err
	}
	defer input.Close()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGHUP, syscall.SIGTERM)
	defer stop()
	fd := int(os.Stdin.Fd())
	original, err := term.MakeRaw(fd)
	if err != nil {
		return nil, err
	}
	defer term.Restore(fd, original)

	toTerminal, fromTerminal := make(chan managedOutputResult, 1), make(chan error, 1)
	go func() {
		code, err := copyManagedOutput(os.Stdout, reader)
		toTerminal <- managedOutputResult{code, err}
	}()
	go func() { fromTerminal <- forwardTerminalInput(conn, input) }()
	return waitManagedFrontend(ctx, conn, toTerminal, fromTerminal)
}

func waitManagedFrontend(ctx context.Context, conn *net.UnixConn, output <-chan managedOutputResult, input <-chan error) (*int, error) {
	for {
		select {
		case got := <-output:
			return &got.code, got.err
		case err := <-input:
			if errors.Is(err, errTerminalSocketWrite) {
				// A failed input send can race with an already buffered
				// exit frame. The output reader supplies the final result.
				input = nil
				_ = conn.SetReadDeadline(time.Now().Add(managedExitReadTimeout))
				continue
			}
			if errors.Is(err, errDetachTerminal) || errors.Is(err, io.EOF) || errors.Is(err, syscall.EIO) {
				return nil, nil
			}
			return nil, err
		case <-ctx.Done():
			return nil, nil
		}
	}
}

func copyManagedOutput(out io.Writer, reader *bufio.Reader) (int, error) {
	var header [2]byte
	for {
		if _, err := io.ReadFull(reader, header[:]); err != nil {
			return 0, fmt.Errorf("connection closed before an exit status: %w", err)
		}
		size := binary.BigEndian.Uint16(header[:])
		if size == 0 {
			code, err := reader.ReadByte()
			return int(code), err
		}
		if size > managedOutputSize {
			return 0, errors.New("invalid terminal output frame")
		}
		if _, err := io.CopyN(out, reader, int64(size)); err != nil {
			return 0, err
		}
	}
}

func forwardTerminalInput(conn io.Writer, input io.Reader) error {
	var buf [4096]byte
	for {
		n, err := input.Read(buf[:])
		if n > 0 {
			data := buf[:n]
			detach := bytes.IndexByte(data, 0x1d) // Ctrl-]
			if detach >= 0 {
				data = data[:detach]
			}
			if len(data) != 0 {
				if _, writeErr := conn.Write(data); writeErr != nil {
					return fmt.Errorf("%w: %v", errTerminalSocketWrite, writeErr)
				}
			}
			if detach >= 0 {
				return errDetachTerminal
			}
		}
		if err != nil {
			return err
		}
	}
}
