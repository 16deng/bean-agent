//go:build linux || darwin

package outbox

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/16deng/bean-agent/internal/coding"
	"github.com/16deng/bean-agent/internal/domain"
)

type unavailableReads struct{ copyStore }

func (unavailableReads) ReadCopy(string) ([]byte, error) {
	return nil, os.ErrPermission
}

func TestSaveSucceedsEvenWhenPendingCopyIsTemporarilyUnreadable(t *testing.T) {
	box, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer box.Close()

	files := box.files
	box.files = unavailableReads{files}
	key := Key{Run: 1, Attempt: "worker-attempt"}
	code := coding.Baseline
	saved, err := box.Save(key, code)
	if err != nil || saved.Key != key || saved.Hash != domain.Hash(code) {
		t.Fatalf("durable save = %+v, %v", saved.Key, err)
	}
	if _, err := box.Load(key); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("load with read error = %v", err)
	}
	box.files = files
	reopened, err := box.Load(key)
	if err != nil || !bytes.Equal(reopened.Code, code) || reopened.Hash != saved.Hash {
		t.Fatalf("load after read recovery = %v", err)
	}
}

func TestPendingCodeSurvivesUntilMatchingReceipt(t *testing.T) {
	dir := t.TempDir()
	b, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	code := bytes.Replace(coding.Baseline, []byte("day > start && day <= next"), []byte("day >= start && day < next"), 1)
	key := Key{Run: 1, Attempt: "worker-attempt"}
	p, err := b.Save(key, code)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = b.Save(key, coding.Baseline); err == nil {
		t.Fatal("overwrote the first candidate")
	}
	if err = b.Close(); err != nil {
		t.Fatal(err)
	}
	b, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	resumed, err := b.Load(key)
	if err != nil || !bytes.Equal(resumed.Code, code) || resumed.Hash != p.Hash {
		t.Fatal("pending copy lost", err)
	}
	for _, bad := range []domain.ResultReceipt{
		{Run: 2, Attempt: p.Attempt, Hash: p.Hash, State: "applied"},
		{Run: 1, Attempt: "old", Hash: p.Hash, State: "already_applied"},
		{Run: 1, Attempt: p.Attempt, Hash: domain.Hash(nil), State: "applied"},
		{Run: 1, Attempt: p.Attempt, Hash: p.Hash, State: "queued"},
	} {
		if err = b.Confirm(p, bad); err != domain.BadArtifact {
			t.Fatal(err)
		}
		if _, err = b.Load(key); err != nil {
			t.Fatal("lost on bad acknowledgement", err)
		}
	}
	ack := domain.ResultReceipt{Run: 1, Attempt: p.Attempt, Hash: p.Hash, State: "already_applied"}
	path := filepath.Join(dir, "pending", "run-1", p.Attempt, "candidate.go")
	if err = os.WriteFile(path, []byte("local change"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = b.Confirm(p, ack); !errors.Is(err, domain.Changed) {
		t.Fatal("removed changed local file", err)
	}
	if actual, err := os.ReadFile(path); err != nil || string(actual) != "local change" {
		t.Fatal("lost changed bytes", err)
	}
	if err = os.WriteFile(path, code, 0600); err != nil {
		t.Fatal(err)
	}
	if err = b.Confirm(p, ack); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("matching copy not cleaned", err)
	}
	if err = b.Confirm(p, ack); err != nil {
		t.Fatal("duplicate receipt", err)
	}
	t.Logf("reopened Run 1/%s at %s; unsuitable receipts retained the bytes; confirmed %s removed only the candidate", p.Attempt, p.Hash, ack.State)
}

func TestLoadKeepsUnpublishedCandidate(t *testing.T) {
	root := t.TempDir()
	box, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer box.Close()
	key := Key{Run: 1, Attempt: "interrupted"}
	dir, err := key.dir()
	if err != nil {
		t.Fatal(err)
	}
	code := []byte("package ledger\n")
	if err := box.files.SaveCopy(dir+"/sha256", []byte(domain.Hash(code))); err != nil {
		t.Fatal(err)
	}
	const stage = ".saving-candidate.go"
	if _, err := box.Load(key); !errors.Is(err, os.ErrNotExist) || strings.Contains(err.Error(), stage) {
		t.Fatalf("ordinary missing candidate = %v", err)
	}
	path := filepath.Join(root, dir, stage)
	for _, data := range [][]byte{code[:4], code} {
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		p, err := box.Load(key)
		if !errors.Is(err, os.ErrNotExist) || p.Code != nil || !strings.Contains(err.Error(), stage) ||
			!strings.Contains(err.Error(), "may be incomplete") || !strings.Contains(err.Error(), "compare") {
			t.Fatalf("load with %d staged bytes = %v", len(data), err)
		}
		if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, data) {
			t.Fatalf("changed staged copy: %v", err)
		}
		if _, err := os.Lstat(filepath.Join(root, dir, "candidate.go")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("published staged copy: %v", err)
		}
	}
}

func TestInterruptedLocalWritesAndCleanup(t *testing.T) {
	root := t.TempDir()
	k := Key{1, "interrupted"}
	dir := filepath.Join(root, "pending", "run-1", k.Attempt)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	code := coding.Baseline
	temp := filepath.Join(dir, ".saving-candidate.go")
	// Process exited midway through writing its private, unpublished file.
	if err := os.WriteFile(temp, code[:8], 0600); err != nil {
		t.Fatal(err)
	}
	b, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	p, err := b.Save(k, code)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = os.Lstat(temp); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("left interrupted write", err)
	}
	candidate := filepath.Join(dir, "candidate.go")
	capture := filepath.Join(dir, ".ack-candidate.go")
	ack := domain.ResultReceipt{Run: k.Run, Attempt: k.Attempt, Hash: p.Hash, State: "applied"}
	// The confirmation process exited between moving the file and unlinking it.
	if err = os.Rename(candidate, capture); err != nil {
		t.Fatal(err)
	}
	if got, err := b.Load(k); err != nil || !bytes.Equal(got.Code, code) {
		t.Fatal("capture not recovered", err)
	}
	if err = os.Rename(candidate, capture); err != nil {
		t.Fatal(err)
	}
	if err = b.Confirm(p, ack); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{capture, candidate} {
		if _, err = os.Lstat(name); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("hidden confirmed file", err)
		}
	}
	// A replaced entry must survive if it was captured just before interruption.
	edited := []byte("locally edited")
	if err = os.WriteFile(capture, edited, 0600); err != nil {
		t.Fatal(err)
	}
	if err = b.Confirm(p, ack); !errors.Is(err, domain.Changed) {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(candidate); err != nil || !bytes.Equal(got, edited) {
		t.Fatal("lost local edit", err)
	}
	if err = os.WriteFile(capture, code, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = b.Load(k); !errors.Is(err, domain.Changed) {
		t.Fatal("two occupied names were not reported", err)
	}
	for _, name := range []string{capture, candidate} {
		if _, err = os.Lstat(name); err != nil {
			t.Fatal("lost conflicting file", err)
		}
	}
}
