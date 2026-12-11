package followlocal

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"io"
	"testing"

	"github.com/16deng/bean-agent/internal/domain"
)

func TestLocalProofScope(t *testing.T) {
	key := domain.Hash([]byte("only used as a synthetic application main credential"))
	bridge := bytes.Repeat([]byte{1}, challengeBytes)
	control := bytes.Repeat([]byte{2}, challengeBytes)
	next := bytes.Repeat([]byte{3}, challengeBytes)
	valid := localProof(key, "bridge", 42, 43, bridge, control)
	for _, candidate := range [][]byte{
		localProof(key, "control", 42, 43, bridge, control),
		localProof(key, "bridge", 44, 43, bridge, control),
		localProof(key, "bridge", 42, 44, bridge, control),
		localProof(key, "bridge", 42, 43, next, control),
		localProof(key, "bridge", 42, 43, bridge, next),
	} {
		if hmac.Equal(valid, candidate) {
			t.Fatal("proof failed to bind direction, peer or challenge")
		}
	}
}

func TestLocalBridgeVerifiesControlBeforeSendingProof(t *testing.T) {
	key := domain.Hash([]byte("another synthetic application main credential"))
	bridge := bytes.Repeat([]byte{1}, challengeBytes)
	control := bytes.Repeat([]byte{2}, challengeBytes)
	for _, auth := range []bool{false, true} {
		frame := append([]byte(nil), control...)
		var want []byte
		var wantErr error
		if auth {
			frame = append(frame, localProof(key, "control", 42, 43, bridge, control)...)
			want = append(bytes.Clone(bridge), localProof(key, "bridge", 42, 43, bridge, control)...)
		} else {
			frame = append(frame, make([]byte, sha256.Size)...)
			want, wantErr = bridge, domain.Denied
		}
		var written bytes.Buffer
		ioPair := struct {
			io.Reader
			io.Writer
		}{bytes.NewReader(frame), &written}
		err := authenticateControl(ioPair, key, 42, 43, bridge)
		if err != wantErr || !bytes.Equal(written.Bytes(), want) {
			t.Fatalf("authenticated=%t: wrote %d bytes; err=%v", auth, written.Len(), err)
		}
	}
}
