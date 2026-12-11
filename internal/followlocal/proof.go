package followlocal

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"io"

	"github.com/16deng/bean-agent/internal/domain"
)

const challengeBytes = 16

// The two proof directions are distinct. The PIDs are the caller's own PID
// and the kernel-reported peer PID, in bridge/control order on both sides.
func localProof(key, direction string, bridgePID, controlPID int, bridgeNonce, controlNonce []byte) []byte {
	mac := hmac.New(sha256.New, []byte(key))
	_, _ = io.WriteString(mac, "bean-follow-local-v1:"+direction+"\x00")
	var ids [16]byte
	binary.BigEndian.PutUint64(ids[:8], uint64(bridgePID))
	binary.BigEndian.PutUint64(ids[8:], uint64(controlPID))
	_, _ = mac.Write(ids[:])
	_, _ = mac.Write(bridgeNonce)
	_, _ = mac.Write(controlNonce)
	return mac.Sum(nil)
}

func authenticateControl(conn io.ReadWriter, key string, bridgePID, controlPID int, bridgeNonce []byte) error {
	if _, err := conn.Write(bridgeNonce); err != nil {
		return err
	}
	var frame [challengeBytes + sha256.Size]byte
	if _, err := io.ReadFull(conn, frame[:]); err != nil {
		return err
	}
	controlNonce := frame[:challengeBytes]
	want := localProof(key, "control", bridgePID, controlPID, bridgeNonce, controlNonce)
	if !hmac.Equal(frame[challengeBytes:], want) {
		return domain.Denied
	}
	_, err := conn.Write(localProof(key, "bridge", bridgePID, controlPID, bridgeNonce, controlNonce))
	return err
}
