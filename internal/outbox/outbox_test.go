//go:build linux || darwin

package outbox

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/16deng/bean-agent/internal/coding"
	"github.com/16deng/bean-agent/internal/domain"
)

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
