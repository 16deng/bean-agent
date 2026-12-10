//go:build linux || darwin

package project

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/16deng/bean-agent/internal/domain"
)

func TestLinksAndExistingFiles(t *testing.T) {
	r := t.TempDir()
	h, e := Open(r)
	if e != nil {
		t.Fatal(e)
	}
	defer h.Close()
	outside := t.TempDir()
	if e = os.WriteFile(filepath.Join(outside, "monthly.md"), []byte("unselected"), 0600); e != nil {
		t.Fatal(e)
	}
	if e = os.Symlink(outside, filepath.Join(r, "reports")); e != nil {
		t.Fatal(e)
	}
	if _, e = h.Read(domain.Report); e == nil {
		t.Fatal("followed unselected directory")
	}
	if e = os.Symlink(outside, filepath.Join(r, "bean-deliveries")); e != nil {
		t.Fatal(e)
	}
	if e = h.Publish(domain.VersionFile(1), []byte("deliver")); e == nil {
		t.Fatal("followed directory link on write")
	}
	p := domain.CandidateFile(1)
	if e = h.Publish(p, []byte("one")); e != nil {
		t.Fatal(e)
	}
	if e = h.Publish(p, []byte("two")); e == nil {
		t.Fatal("clobbered file")
	}
	if b, e := h.Read(p); e != nil || string(b) != "one" {
		t.Fatal(e)
	}
	if e = h.Publish(p, []byte("one")); e != nil {
		t.Fatal("could not confirm identical file", e)
	}
}
