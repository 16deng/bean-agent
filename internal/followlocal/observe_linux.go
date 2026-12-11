//go:build linux

// Package followlocal observes the lifetime of a locally authenticated bridge.
package followlocal

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"os"
	"strings"
	"time"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/store/postgres"
	"golang.org/x/sys/unix"
)

const (
	maxCredentialBytes = 1024
	challengeBytes     = 16
	probeInterval      = time.Second
	probeTimeout       = 2 * time.Second
)

func validSocket(name string) bool {
	label, abstract := strings.CutPrefix(name, "@")
	return abstract && domain.ValidRequestKey(label)
}

// Listen accepts one local bridge at a time. An abstract address disappears
// with the listener, including on a process crash.
func Listen(ctx context.Context, socket string, db *postgres.Store, observer *postgres.FollowObserver, bootstrap string) (func(), error) {
	if !validSocket(socket) {
		return nil, errors.New("BEAN_FOLLOW_SOCKET requires a Linux abstract name beginning with @")
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	stopListener := context.AfterFunc(ctx, func() { _ = listener.Close() })
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer stopListener()
		defer listener.Close()
		for ctx.Err() == nil {
			conn, err := listener.AcceptUnix()
			if err != nil {
				return
			}
			observe(ctx, conn, db, observer, bootstrap)
		}
	}()
	return func() {
		cancel()
		<-done
	}, nil
}

func peerPID(c *net.UnixConn) (int, bool) {
	raw, err := c.SyscallConn()
	if err != nil {
		return 0, false
	}
	var cred *unix.Ucred
	var peerErr error
	err = raw.Control(func(fd uintptr) {
		cred, peerErr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	})
	if err != nil || peerErr != nil || cred == nil || cred.Pid <= 0 || cred.Uid != uint32(os.Geteuid()) {
		return 0, false
	}
	return int(cred.Pid), true
}

func resolveMain(ctx context.Context, db *postgres.Store, bootstrap, digest string) (domain.Coordinator, error) {
	bounded, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	return db.MainForLocalObservation(bounded, bootstrap, digest)
}

func observe(ctx context.Context, conn *net.UnixConn, db *postgres.Store, observer *postgres.FollowObserver, bootstrap string) {
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	pid, ok := peerPID(conn)
	if !ok || conn.SetReadDeadline(time.Now().Add(probeTimeout)) != nil {
		return
	}
	input := bufio.NewReaderSize(conn, maxCredentialBytes+1)
	credential, err := input.ReadSlice('\n')
	if err != nil || len(credential) < 33 {
		return
	}
	digest := domain.Hash(credential[:len(credential)-1])
	main, err := resolveMain(ctx, db, bootstrap, digest)
	if err != nil {
		return
	}
	defer observer.Invalidate()
	tick := time.NewTicker(probeInterval)
	defer tick.Stop()
	for ctx.Err() == nil {
		stamp := time.Now()
		var challenge, answer [challengeBytes]byte
		if conn.SetDeadline(stamp.Add(probeTimeout)) != nil || ctx.Err() != nil {
			return
		}
		if _, err = rand.Read(challenge[:]); err != nil {
			return
		}
		if _, err = conn.Write(challenge[:]); err != nil {
			return
		}
		if _, err = io.ReadFull(input, answer[:]); err != nil || !bytes.Equal(challenge[:], answer[:]) {
			return
		}
		current, err := resolveMain(ctx, db, bootstrap, digest)
		if err != nil || current != main || time.Since(stamp) > probeTimeout {
			return
		}
		observer.PublishConnection(main, pid, stamp)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// Attach runs for the lifetime of the initialized bridge. A lost connection
// requires a new bridge initialization to attach again.
func Attach(ctx context.Context, socket, token string) {
	if !validSocket(socket) || len(token) < 32 || len(token) > maxCredentialBytes || strings.ContainsAny(token, "\r\n") {
		return
	}
	dialer := net.Dialer{Timeout: probeTimeout}
	raw, err := dialer.DialContext(ctx, "unix", socket)
	if err != nil {
		return
	}
	conn := raw.(*net.UnixConn)
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	if _, ok := peerPID(conn); !ok || conn.SetWriteDeadline(time.Now().Add(probeTimeout)) != nil {
		return
	}
	if _, err = io.WriteString(conn, token+"\n"); err != nil {
		return
	}
	for ctx.Err() == nil {
		var challenge [challengeBytes]byte
		if conn.SetDeadline(time.Now().Add(domain.FollowObservationMaxAge)) != nil {
			return
		}
		if _, err = io.ReadFull(conn, challenge[:]); err != nil {
			return
		}
		if _, err = conn.Write(challenge[:]); err != nil {
			return
		}
	}
}
