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

func TestConflictingSaveRetainsCompleteStage(t *testing.T) {
	root := t.TempDir()
	h, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	dir := filepath.Join(root, "worker")
	if err = os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path, stage := filepath.Join(dir, "candidate.go"), filepath.Join(dir, ".saving-candidate.go")
	if err = os.WriteFile(stage, coding.Baseline, 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, []byte("human edit"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = h.SaveCopy("worker/candidate.go", coding.Baseline); !errors.Is(err, domain.Changed) {
		t.Fatal(err)
	}
	for n, want := range map[string][]byte{path: []byte("human edit"), stage: coding.Baseline} {
		if b, e := os.ReadFile(n); e != nil || !bytes.Equal(b, want) {
			t.Fatal("lost version", n, e)
		}
	}
	if err = os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err = h.SaveCopy("worker/candidate.go", coding.Baseline); err != nil {
		t.Fatal(err)
	}
	if got, e := h.ReadCopy("worker/candidate.go"); e != nil || !bytes.Equal(got, coding.Baseline) {
		t.Fatal("failed to publish complete stage", e)
	}
	if _, err = os.Lstat(stage); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("stage remained", err)
	}
}

func TestCleanupAccountsForEveryStagedCopy(t *testing.T) {
	root := t.TempDir()
	h, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	dir := filepath.Join(root, "worker")
	if err = os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path, stage := filepath.Join(dir, "candidate.go"), filepath.Join(dir, ".saving-candidate.go")
	for _, tc := range []struct {
		candidate, staging string
		conflict           bool
	}{
		{"original", "original", false}, {"", "original", false}, {"manual", "original", true}, {"original", "manual", true}, {"", "partial", true},
	} {
		for n, value := range map[string]string{path: tc.candidate, stage: tc.staging} {
			if value != "" {
				if err = os.WriteFile(n, []byte(value), 0600); err != nil {
					t.Fatal(err)
				}
			}
		}
		err = h.RemoveCopy("worker/candidate.go", []byte("original"))
		if (err != nil) != tc.conflict {
			t.Fatalf("%+v: %v", tc, err)
		}
		for n, value := range map[string]string{path: tc.candidate, stage: tc.staging} {
			got, e := os.ReadFile(n)
			if tc.conflict && value != "" {
				if e != nil || string(got) != value {
					t.Fatal("lost conflict", n, e)
				}
				if e = os.Remove(n); e != nil {
					t.Fatal(e)
				}
			} else if !errors.Is(e, os.ErrNotExist) {
				t.Fatal("uncleaned copy", n, e)
			}
		}
	}
}
