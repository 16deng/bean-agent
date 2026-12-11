//go:build linux

// Package followlocal observes the lifetime of a locally authenticated bridge.
package followlocal

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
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

func resolveMain(ctx context.Context, db *postgres.Store, bootstrap string) (domain.Coordinator, string, error) {
	bounded, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	return db.LocalObservationMain(bounded, bootstrap)
}

func observe(ctx context.Context, conn *net.UnixConn, db *postgres.Store, observer *postgres.FollowObserver, bootstrap string) {
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	pid, ok := peerPID(conn)
	if !ok {
		return
	}
	main, key, err := resolveMain(ctx, db, bootstrap)
	if err != nil {
		return
	}
	defer observer.Invalidate()
	tick := time.NewTicker(probeInterval)
	defer tick.Stop()
	for ctx.Err() == nil {
		stamp := time.Now()
		if conn.SetDeadline(stamp.Add(probeTimeout)) != nil || !authenticateBridge(conn, key, pid, os.Getpid()) {
			return
		}
		current, activeKey, err := resolveMain(ctx, db, bootstrap)
		if err != nil || current != main || activeKey != key || time.Since(stamp) > probeTimeout {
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

func authenticateBridge(conn io.ReadWriter, key string, bridgePID, controlPID int) bool {
	var bridgeNonce [challengeBytes]byte
	if _, err := io.ReadFull(conn, bridgeNonce[:]); err != nil {
		return false
	}
	var frame [challengeBytes + sha256.Size]byte
	controlNonce := frame[:challengeBytes]
	if _, err := rand.Read(controlNonce); err != nil {
		return false
	}
	copy(frame[challengeBytes:], localProof(key, "control", bridgePID, controlPID, bridgeNonce[:], controlNonce))
	if _, err := conn.Write(frame[:]); err != nil {
		return false
	}
	var answer [sha256.Size]byte
	if _, err := io.ReadFull(conn, answer[:]); err != nil {
		return false
	}
	return hmac.Equal(answer[:], localProof(key, "bridge", bridgePID, controlPID, bridgeNonce[:], controlNonce))
}

// Attach runs for the lifetime of the initialized bridge. A lost connection
// requires a new bridge initialization to attach again.
func Attach(ctx context.Context, socket, token string) error {
	if !validSocket(socket) || len(token) < 32 || len(token) > maxCredentialBytes || strings.ContainsAny(token, "\r\n") {
		return domain.Invalid
	}
	dialer := net.Dialer{Timeout: probeTimeout}
	raw, err := dialer.DialContext(ctx, "unix", socket)
	if err != nil {
		return err
	}
	conn := raw.(*net.UnixConn)
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	controlPID, ok := peerPID(conn)
	if !ok {
		return domain.Denied
	}
	key := domain.Hash([]byte(token))
	for ctx.Err() == nil {
		var bridgeNonce [challengeBytes]byte
		if err = conn.SetDeadline(time.Now().Add(domain.FollowObservationMaxAge)); err != nil {
			return err
		}
		if _, err = rand.Read(bridgeNonce[:]); err != nil {
			return err
		}
		if err = authenticateControl(conn, key, os.Getpid(), controlPID, bridgeNonce[:]); err != nil {
			return err
		}
	}
	return ctx.Err()
}
