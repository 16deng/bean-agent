//go:build linux || darwin

package project

import (
	"archive/zip"
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/16deng/bean-agent/internal/domain"

	"golang.org/x/sys/unix"
)

func TestIssueExportDirectorySyncRetry(t *testing.T) {
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir, err := Open(parent)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()

	var archive bytes.Buffer
	z := zip.NewWriter(&archive)
	if _, err := z.Create("delivery.bin"); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	const name = "export.zip"
	path := filepath.Join(parent, name)
	want := IssueExport{File: path, Digest: domain.Hash(archive.Bytes())}
	syncErr := errors.New("forced directory sync failure")
	for _, phase := range []string{"new archive", "identical archive"} {
		t.Run(phase, func(t *testing.T) {
			got, err := publishIssueExport(dir, parent, name, archive.Bytes(), func() error { return syncErr })
			if !errors.Is(err, syncErr) || got != want {
				t.Fatalf("unconfirmed receipt: got %+v, %v; want %+v and directory sync error", got, err, want)
			}
			b, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(b, archive.Bytes()) {
				t.Fatalf("published ZIP not visible or changed: %v", err)
			}
			entries, err := os.ReadDir(parent)
			if err != nil || len(entries) != 1 || entries[0].Name() != name {
				t.Fatalf("expected only the published ZIP: %v, %v", entries, err)
			}
		})
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	got, err := publishIssueExport(dir, parent, name, archive.Bytes(), dir.root.Sync)
	want.DurabilityConfirmed = true
	if err != nil || got != want {
		t.Fatalf("confirmed retry: got %+v, %v; want %+v", got, err, want)
	}
	after, err := os.Stat(path)
	if err != nil || !os.SameFile(before, after) {
		t.Fatalf("retry replaced the archive: %v", err)
	}
}

func TestIssueExportPrivateUnderStrictUmask(t *testing.T) {
	parent := t.TempDir()
	h, err := Open(parent)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()

	old := unix.Umask(0777)
	defer unix.Umask(old)
	data := []byte("deterministic synthetic archive")
	first, err := publishIssueExport(h, parent, "archive.zip", data, h.root.Sync)
	if err != nil || !first.DurabilityConfirmed {
		t.Fatalf("archive publication: %+v, %v", first, err)
	}
	info, err := os.Stat(first.File)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("archive permissions = %o, want 600", info.Mode().Perm())
	}
	second, err := publishIssueExport(h, parent, "archive.zip", data, h.root.Sync)
	if err != nil || second != first {
		t.Fatalf("idempotent publication: %+v, %v", second, err)
	}
}
