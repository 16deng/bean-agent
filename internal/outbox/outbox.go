// Package outbox keeps tested bytes on the worker until the control service
// acknowledges that exact attempt. The original project is never opened here.
package outbox

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/project"
)

type Key struct {
	Run     int
	Attempt string
}
type Pending struct {
	Key
	Hash string
	Code []byte
}
type copyStore interface {
	Close() error
	SaveCopy(string, []byte) error
	ReadCopy(string) ([]byte, error)
	RemoveCopy(string, []byte) error
}

type Box struct{ files copyStore }

func Open(dir string) (*Box, error) {
	if !filepath.IsAbs(dir) {
		return nil, domain.Invalid
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	h, err := project.Open(dir)
	if err != nil {
		return nil, err
	}
	return &Box{h}, nil
}
func (b *Box) Close() error { return b.files.Close() }
func (k Key) dir() (string, error) {
	if k.Run < 1 || !domain.ValidRequestKey(k.Attempt) {
		return "", domain.Invalid
	}
	return fmt.Sprintf("pending/run-%d/%s", k.Run, k.Attempt), nil
}

// Save completes both durable writes before a caller can transmit the result.
// Retaining the short digest also prevents reuse of the attempt for new bytes.
func (b *Box) Save(k Key, code []byte) (Pending, error) {
	dir, err := k.dir()
	if err != nil {
		return Pending{}, err
	}
	if len(code) == 0 || len(code) > domain.MaxReport {
		return Pending{}, domain.Invalid
	}
	hash := domain.Hash(code)
	if err = b.files.SaveCopy(dir+"/sha256", []byte(hash)); err != nil {
		return Pending{}, err
	}
	if err = b.files.SaveCopy(dir+"/candidate.go", code); err != nil {
		return Pending{}, err
	}
	// SaveCopy checks existing bytes and syncs each published file. A
	// subsequent read can fail even after the copy is durable. Resend
	// reads and validates the on-disk copy before contacting control.
	return Pending{Key: k, Hash: hash, Code: bytes.Clone(code)}, nil
}
func (b *Box) Load(k Key) (Pending, error) {
	dir, err := k.dir()
	if err != nil {
		return Pending{}, err
	}
	hash, err := b.files.ReadCopy(dir + "/sha256")
	if err != nil {
		return Pending{}, err
	}
	code, err := b.files.ReadCopy(dir + "/candidate.go")
	if err != nil {
		return Pending{}, err
	}
	if domain.Hash(code) != string(hash) {
		return Pending{}, domain.Changed
	}
	return Pending{Key: k, Hash: string(hash), Code: code}, nil
}
func (b *Box) Confirm(p Pending, r domain.ResultReceipt) error {
	dir, err := p.Key.dir()
	if err != nil {
		return err
	}
	if (r.State != "applied" && r.State != "already_applied") || r.Run != p.Run || r.Attempt != p.Attempt ||
		r.Hash != p.Hash || !domain.ValidDigest(r.Hash) || domain.Hash(p.Code) != p.Hash {
		return domain.BadArtifact
	}
	manifest, err := b.files.ReadCopy(dir + "/sha256")
	if err != nil {
		return err
	}
	if string(manifest) != p.Hash {
		return domain.Changed
	}
	err = b.files.RemoveCopy(dir+"/candidate.go", p.Code)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	} // Another matching acknowledgement already cleaned it.
	return err
}
