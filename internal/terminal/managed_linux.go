//go:build linux

package terminal

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const managedHandshakeTimeout = 3 * time.Second
const managedOutputSize = 4096

type managedRequest struct {
	Action string `json:"action"`
	ID     string `json:"id,omitempty"`
	Rows   uint16 `json:"rows,omitempty"`
	Cols   uint16 `json:"cols,omitempty"`
}

type managedReply struct {
	ID       string `json:"id,omitempty"`
	PID      int    `json:"pid,omitempty"`
	Attached bool   `json:"attached"`
	ExitCode *int   `json:"exit_code"`
	Error    string `json:"error,omitempty"`
}

type managedServer struct {
	listener  *net.UnixListener
	program   string
	directory string
	key       managedKey

	acceptDone chan struct{}
	handlers   sync.WaitGroup
	mu         sync.Mutex
	clients    map[*net.UnixConn]struct{}
	stopping   bool
	current    *managedSession
}

// ServeManaged holds a single project's PTY. The working directory must
// identify the same open project directory as the control service.
func ServeManaged(name, program, directory, owner string) (io.Closer, error) {
	addr, err := managedAddress(name)
	if err != nil {
		return nil, err
	}
	if !filepath.IsAbs(program) {
		return nil, errors.New("BEAN_TERMINAL_PROGRAM must be an absolute executable")
	}
	info, err := os.Stat(program)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
		return nil, errors.New("BEAN_TERMINAL_PROGRAM must be an absolute executable")
	}
	listener, err := net.ListenUnix("unix", addr)
	if err != nil {
		return nil, fmt.Errorf("listen for managed terminal: %w", err)
	}
	s := &managedServer{
		listener: listener, program: program, directory: directory, key: newManagedKey(owner),
		acceptDone: make(chan struct{}), clients: make(map[*net.UnixConn]struct{}),
	}
	go s.accept()
	return s, nil
}

func managedAddress(name string) (*net.UnixAddr, error) {
	if len(name) < 2 || len(name) > 96 || name[0] != '@' {
		return nil, errors.New("BEAN_TERMINAL_SOCKET must be a Linux abstract name beginning with @")
	}
	for _, c := range name[1:] {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.') {
			return nil, errors.New("invalid managed terminal socket name")
		}
	}
	return &net.UnixAddr{Name: name, Net: "unix"}, nil
}

func (s *managedServer) accept() {
	defer close(s.acceptDone)
	for {
		conn, err := s.listener.AcceptUnix()
		if err != nil {
			return
		}
		s.mu.Lock()
		if len(s.clients) >= 8 {
			s.mu.Unlock()
			_ = conn.Close()
			continue
		}
		s.clients[conn] = struct{}{}
		s.handlers.Add(1)
		s.mu.Unlock()
		go s.handle(conn)
	}
}

func (s *managedServer) Close() error {
	_ = s.listener.Close()
	<-s.acceptDone
	s.mu.Lock()
	s.stopping = true
	for conn := range s.clients {
		_ = conn.Close()
	}
	current := s.current
	s.mu.Unlock()
	if current != nil {
		_ = current.child.Process.Kill()
		<-current.done
	}
	s.handlers.Wait()
	return nil
}

func readManagedJSON(r *bufio.Reader, into any) error {
	line, err := r.ReadSlice('\n')
	if err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(line))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(into); err != nil {
		return err
	}
	if err := decoder.Decode(new(json.RawMessage)); err != io.EOF {
		return errors.New("invalid managed terminal frame")
	}
	return nil
}

func (s *managedServer) handle(conn *net.UnixConn) {
	defer s.handlers.Done()
	defer func() {
		_ = conn.Close()
		s.mu.Lock()
		delete(s.clients, conn)
		s.mu.Unlock()
	}()
	_ = conn.SetDeadline(time.Now().Add(managedHandshakeTimeout))
	if verifyManagedPeer(conn, s.key, false) != nil {
		return
	}
	reader := bufio.NewReaderSize(conn, 512)
	var req managedRequest
	if readManagedJSON(reader, &req) != nil {
		return
	}
	reply, session, attached := s.command(req, conn)
	if attached != nil {
		defer session.release(attached)
	}
	if json.NewEncoder(conn).Encode(reply) != nil || attached == nil {
		return
	}
	_ = conn.SetDeadline(time.Time{})
	session.bridge(reader, attached)
}

func (s *managedServer) command(req managedRequest, conn *net.UnixConn) (managedReply, *managedSession, *managedAttachment) {
	if !req.valid() {
		return managedReply{Error: "invalid terminal request"}, nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopping {
		return managedReply{Error: "managed terminal service stopping"}, nil, nil
	}
	if req.Action == "start" {
		if s.current != nil && !s.current.available() {
			return managedReply{Error: "managed terminal already exists"}, nil, nil
		}
		attachment := newManagedAttachment(conn)
		next, err := startManaged(s.program, s.directory, req, attachment)
		if err != nil {
			return managedReply{Error: "could not start configured terminal program"}, nil, nil
		}
		s.current = next
		return managedReply{ID: next.id, PID: next.child.Process.Pid, Attached: true}, next, attachment
	}
	if s.current == nil || (req.ID != "" && req.ID != s.current.id) {
		return managedReply{Error: "managed terminal session not found"}, nil, nil
	}
	return s.current.attach(req, conn)
}

func (r managedRequest) valid() bool {
	switch r.Action {
	case "start":
		return r.ID == "" && r.Rows > 0 && r.Cols > 0
	case "attach":
		return validManagedID(r.ID) && r.Rows > 0 && r.Cols > 0
	case "status":
		return (r.ID == "" || validManagedID(r.ID)) && r.Rows == 0 && r.Cols == 0
	}
	return false
}

func validManagedID(id string) bool {
	data, err := hex.DecodeString(id)
	return err == nil && len(data) == 16 && hex.EncodeToString(data) == id
}

type managedSession struct {
	id      string
	master  *os.File
	child   *exec.Cmd
	exiting chan struct{}
	done    chan struct{}

	mu       sync.Mutex
	user     *managedAttachment
	exitCode *int
}

type managedAttachment struct {
	conn   *net.UnixConn
	output chan []byte
	done   chan struct{}
}

func newManagedAttachment(conn *net.UnixConn) *managedAttachment {
	return &managedAttachment{conn: conn, output: make(chan []byte, 16), done: make(chan struct{})}
}

func startManaged(program, directory string, req managedRequest, attachment *managedAttachment) (*managedSession, error) {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return nil, err
	}
	master, slave, err := openManagedPTY(req)
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(program)
	cmd.Dir = directory
	cmd.Env = terminalEnvironment()
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0, Pdeathsig: syscall.SIGKILL}
	session := &managedSession{
		id: hex.EncodeToString(id[:]), master: master, child: cmd,
		exiting: make(chan struct{}), done: make(chan struct{}), user: attachment,
	}
	started := make(chan error, 1)
	go func() {
		// Linux links Pdeathsig to the thread that started the child.
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		err := cmd.Start()
		_ = slave.Close()
		started <- err
		if err == nil {
			session.wait()
		}
	}()
	if err := <-started; err != nil {
		_ = master.Close()
		return nil, err
	}
	return session, nil
}

func openManagedPTY(req managedRequest) (*os.File, *os.File, error) {
	fd, err := unix.Open("/dev/ptmx", unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	master := os.NewFile(uintptr(fd), "managed PTY master")
	if err := unix.IoctlSetPointerInt(fd, unix.TIOCSPTLCK, 0); err != nil {
		_ = master.Close()
		return nil, nil, err
	}
	slaveFD, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), unix.TIOCGPTPEER, unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC)
	if errno != 0 {
		_ = master.Close()
		return nil, nil, errno
	}
	slave := os.NewFile(slaveFD, "managed PTY slave")
	if err := setManagedSize(master, req); err != nil {
		_ = slave.Close()
		_ = master.Close()
		return nil, nil, err
	}
	return master, slave, nil
}

func setManagedSize(master *os.File, req managedRequest) error {
	raw, err := master.SyscallConn()
	if err != nil {
		return err
	}
	var ioctlErr error
	if err := raw.Control(func(fd uintptr) {
		ioctlErr = unix.IoctlSetWinsize(int(fd), unix.TIOCSWINSZ, &unix.Winsize{Row: req.Rows, Col: req.Cols})
	}); err != nil {
		return err
	}
	return ioctlErr
}

func (p *managedSession) available() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.exitCode != nil && p.user == nil
}

func (p *managedSession) attach(req managedRequest, conn *net.UnixConn) (managedReply, *managedSession, *managedAttachment) {
	p.mu.Lock()
	defer p.mu.Unlock()
	state := managedReply{ID: p.id, PID: p.child.Process.Pid, Attached: p.user != nil, ExitCode: p.exitCode}
	if req.Action == "status" || state.ExitCode != nil {
		return state, nil, nil
	}
	if state.Attached {
		return managedReply{Error: "managed terminal already attached"}, nil, nil
	}
	if err := setManagedSize(p.master, req); err != nil {
		return managedReply{Error: "managed terminal unavailable; check its status"}, nil, nil
	}
	p.user = newManagedAttachment(conn)
	state.Attached = true
	return state, p, p.user
}

func (p *managedSession) release(a *managedAttachment) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.user == a {
		p.user = nil
		close(a.done)
	}
}

func (a *managedAttachment) queueOutput(data []byte) {
	data = bytes.Clone(data)
	select {
	case a.output <- data:
		return
	default:
	}
	timer := time.NewTimer(time.Second)
	defer timer.Stop()
	select {
	case a.output <- data:
	case <-a.done:
	case <-timer.C:
		_ = a.conn.Close()
	}
}

func (p *managedSession) wait() {
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		var buf [managedOutputSize]byte
		for {
			n, err := p.master.Read(buf[:])
			if n > 0 {
				p.mu.Lock()
				a := p.user
				p.mu.Unlock()
				if a != nil {
					a.queueOutput(buf[:n])
				}
			}
			if err != nil {
				return
			}
		}
	}()
	waitErr := p.child.Wait()
	close(p.exiting)
	// A descendant may still hold the slave. Preserve the direct child's last
	// output without waiting indefinitely for inherited descriptors.
	timer := time.NewTimer(250 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-drained:
	case <-timer.C:
	}
	_ = p.master.Close()
	<-drained
	code := p.child.ProcessState.ExitCode()
	if status, ok := p.child.ProcessState.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		code = 128 + int(status.Signal())
	}
	if waitErr == nil {
		code = 0
	}
	p.mu.Lock()
	p.exitCode = &code
	close(p.done)
	p.mu.Unlock()
}

func (p *managedSession) bridge(reader io.Reader, a *managedAttachment) {
	peerDone := make(chan struct{})
	go func() {
		defer close(peerDone)
		var buf [4096]byte
		writeOpen := true
		for {
			n, err := reader.Read(buf[:])
			if n > 0 && writeOpen {
				if writeErr := p.writeInput(buf[:n]); writeErr != nil {
					// Closing the PTY input as the child exits does not mean
					// that the frontend left. Keep the output and its final
					// exit frame available to the same connection.
					writeOpen = false
					if !errors.Is(writeErr, os.ErrClosed) && !errors.Is(writeErr, unix.EIO) {
						select {
						case <-p.exiting:
						default:
							return
						}
					}
				}
			}
			if err != nil {
				return
			}
		}
	}()
	defer func() {
		_ = a.conn.Close()
		<-peerDone
	}()
	write := func(data []byte) bool {
		_ = a.conn.SetWriteDeadline(time.Now().Add(time.Second))
		header := binary.BigEndian.AppendUint16(nil, uint16(len(data)))
		_, err := a.conn.Write(header)
		if err == nil {
			_, err = a.conn.Write(data)
		}
		return err == nil
	}
	for {
		select {
		case <-peerDone:
			return
		case data := <-a.output:
			if !write(data) {
				return
			}
		case <-p.done:
			// No bytes can be queued after the process status is published.
			for len(a.output) > 0 {
				if !write(<-a.output) {
					return
				}
			}
			// A zero-length frame carries the status of this exact child.
			_ = a.conn.SetWriteDeadline(time.Now().Add(time.Second))
			_, _ = a.conn.Write([]byte{0, 0, byte(*p.exitCode)})
			return
		}
	}
}

func (p *managedSession) writeInput(data []byte) error {
	select {
	case <-p.exiting:
		return os.ErrClosed
	default:
	}
	if err := p.master.SetWriteDeadline(time.Now().Add(time.Second)); err != nil {
		return err
	}
	_, err := p.master.Write(data)
	return err
}
