//go:build linux

package mux

import (
	"errors"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sys/unix"
)

// inputPump forwards terminal keystrokes while remaining pausable: a remote
// SSH takeover needs exclusive ownership of stdin until ssh exits.
type inputPump struct {
	in       *os.File
	paused   atomic.Bool
	mu       sync.Mutex
	stop     chan struct{}
	stopOnce sync.Once
}

func newInputPump(in *os.File) *inputPump {
	return &inputPump{in: in, stop: make(chan struct{})}
}

// Pause blocks until no read is in flight and prevents new reads.
func (p *inputPump) Pause() {
	p.paused.Store(true)
	p.mu.Lock()
	p.mu.Unlock()
}

// Resume allows terminal input forwarding again.
func (p *inputPump) Resume() {
	p.paused.Store(false)
}

func (p *inputPump) Close() {
	p.stopOnce.Do(func() { close(p.stop) })
}

func (p *inputPump) Run(onData func([]byte), onEOF func()) {
	fd := int32(p.in.Fd())
	buf := make([]byte, 256)
	for {
		select {
		case <-p.stop:
			return
		default:
		}
		p.mu.Lock()
		if p.paused.Load() {
			p.mu.Unlock()
			time.Sleep(20 * time.Millisecond)
			continue
		}
		fds := []unix.PollFd{{Fd: fd, Events: unix.POLLIN}}
		n, err := unix.Poll(fds, 100)
		if err != nil {
			p.mu.Unlock()
			if errors.Is(err, unix.EINTR) {
				continue
			}
			if onEOF != nil {
				onEOF()
			}
			return
		}
		if n == 0 {
			p.mu.Unlock()
			continue
		}
		if fds[0].Revents&unix.POLLNVAL != 0 {
			p.mu.Unlock()
			if onEOF != nil {
				onEOF()
			}
			return
		}
		if fds[0].Revents&(unix.POLLIN|unix.POLLHUP|unix.POLLERR) == 0 {
			p.mu.Unlock()
			continue
		}
		if p.paused.Load() {
			p.mu.Unlock()
			continue
		}
		readN, readErr := p.in.Read(buf)
		p.mu.Unlock()
		if readN > 0 && onData != nil {
			onData(append([]byte(nil), buf[:readN]...))
		}
		if readErr != nil {
			if onEOF != nil {
				onEOF()
			}
			return
		}
	}
}
