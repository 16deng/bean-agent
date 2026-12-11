//go:build linux

package terminal

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"os"

	"golang.org/x/sys/unix"
)

type managedKey [sha256.Size]byte

func newManagedKey(owner string) managedKey {
	return sha256.Sum256([]byte(owner))
}

func managedPeer(conn *net.UnixConn) (*unix.Ucred, error) {
	raw, err := conn.SyscallConn()
	if err != nil {
		return nil, err
	}
	var cred *unix.Ucred
	if err := raw.Control(func(fd uintptr) {
		cred, _ = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	}); err != nil {
		return nil, err
	}
	if cred == nil || cred.Uid != uint32(os.Geteuid()) || cred.Pid <= 0 {
		return nil, errors.New("managed terminal requires a same-user local peer")
	}
	return cred, nil
}

// Each side authenticates this exchange and its kernel-identified peer.
// The client proves ownership only after verifying the service.
func verifyManagedPeer(conn *net.UnixConn, key managedKey, client bool) error {
	peer, err := managedPeer(conn)
	if err != nil {
		return err
	}
	var clientNonce, serverNonce [sha256.Size]byte
	var clientPID, serverPID = uint32(os.Getpid()), uint32(peer.Pid)
	if !client {
		clientPID, serverPID = serverPID, clientPID
	}
	tag := func(side byte) []byte {
		var identities [8]byte
		binary.BigEndian.PutUint32(identities[:4], clientPID)
		binary.BigEndian.PutUint32(identities[4:], serverPID)
		mac := hmac.New(sha256.New, key[:])
		mac.Write([]byte("bean.managed-terminal/1"))
		mac.Write([]byte{side})
		mac.Write(identities[:])
		mac.Write(clientNonce[:])
		mac.Write(serverNonce[:])
		return mac.Sum(nil)
	}
	if client {
		if _, err := rand.Read(clientNonce[:]); err != nil {
			return err
		}
		if _, err := conn.Write(clientNonce[:]); err != nil {
			return err
		}
		var response [2 * sha256.Size]byte
		if _, err := io.ReadFull(conn, response[:]); err != nil {
			return err
		}
		copy(serverNonce[:], response[:sha256.Size])
		if !hmac.Equal(response[sha256.Size:], tag('s')) {
			return errors.New("cannot verify managed terminal service")
		}
		_, err := conn.Write(tag('c'))
		return err
	}
	if _, err := io.ReadFull(conn, clientNonce[:]); err != nil {
		return err
	}
	if _, err := rand.Read(serverNonce[:]); err != nil {
		return err
	}
	if _, err := conn.Write(append(serverNonce[:], tag('s')...)); err != nil {
		return err
	}
	var proof [sha256.Size]byte
	if _, err := io.ReadFull(conn, proof[:]); err != nil {
		return err
	}
	if !hmac.Equal(proof[:], tag('c')) {
		return errors.New("managed terminal owner not confirmed")
	}
	return nil
}
