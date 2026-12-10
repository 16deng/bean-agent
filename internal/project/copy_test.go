//go:build linux || darwin

package project

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/16deng/bean-agent/internal/coding"
	"github.com/16deng/bean-agent/internal/domain"
)

func TestPrivateCodeCopyRecovery(t *testing.T) {
	root := t.TempDir()
	h, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	const rel = "worker/candidate.go"
	path := filepath.Join(root, rel)
	if err = h.SaveCopy(rel, coding.Baseline); err != nil {
		t.Fatal(err)
	}
	if err = h.SaveCopy(rel, []byte("different")); !errors.Is(err, domain.Changed) {
		t.Fatal("overwrote candidate", err)
	}
	capture := filepath.Join(filepath.Dir(path), ".ack-candidate.go")
	if err = os.Rename(path, capture); err != nil {
		t.Fatal(err)
	}
	if data, err := h.ReadCopy(rel); err != nil || !bytes.Equal(data, coding.Baseline) {
		t.Fatal("could not reopen captured version", err)
	}
	alias := filepath.Join(root, "outside-copy.go")
	if err = os.Link(path, alias); err != nil {
		t.Fatal(err)
	}
	if _, err = h.ReadCopy(rel); !errors.Is(err, domain.Denied) {
		t.Fatal("accepted externally hard-linked source", err)
	}
	if err = os.Remove(alias); err != nil {
		t.Fatal(err)
	}
	if err = h.RemoveCopy(rel, coding.Baseline); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("candidate still present", err)
	}
	if _, err = os.Lstat(capture); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("capture still present", err)
	}
}
