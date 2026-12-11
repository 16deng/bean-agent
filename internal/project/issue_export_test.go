//go:build linux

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

func TestIssueExportRejectsInvalidPathEncoding(t *testing.T) {
	if _, err := issueExportAbsolutePath("/fixture/" + string([]byte{0xff})); !errors.Is(err, domain.Invalid) {
		t.Fatalf("path cannot be returned exactly in JSON: %v", err)
	}
}

func TestIssueExportPreservesDirectoryLookup(t *testing.T) {
	base := t.TempDir()
	if err := os.MkdirAll(filepath.Join(base, "resolved", "sub"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("resolved/sub", filepath.Join(base, "link")); err != nil {
		t.Fatal(err)
	}
	t.Chdir(base)
	cwd, err := unix.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for _, input := range []string{"link//..//", cwd + "/link//..//"} {
		parent, err := issueExportAbsolutePath(input)
		if err != nil {
			t.Fatal(err)
		}
		dir, err := Open(parent)
		if err != nil {
			t.Fatal(err)
		}
		const name = "archive.zip"
		data := []byte("synthetic archive")
		got, err := publishIssueExport(dir, parent, name, data, dir.root.Sync)
		dir.Close()
		if err != nil || !got.DurabilityConfirmed || got.File != cwd+"/link//../"+name {
			t.Fatalf("publication through %q: got %+v, %v", input, got, err)
		}
		want, err := os.Stat(filepath.Join(base, "resolved", name))
		if err != nil {
			t.Fatal(err)
		}
		actual, err := os.Stat(got.File)
		if err != nil || !os.SameFile(want, actual) {
			t.Fatalf("receipt does not resolve to the intended archive: %v", err)
		}
		if _, err := os.Lstat(filepath.Join(base, name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("archive must not appear in the lexically collapsed directory: %v", err)
		}
	}
	for _, suffix := range []string{"/link", "/link//"} {
		parent, err := issueExportAbsolutePath(cwd + suffix)
		if err != nil {
			t.Fatal(err)
		}
		if dir, err := Open(parent); err == nil {
			dir.Close()
			t.Fatalf("opened final symlink at %q", suffix)
		}
	}
}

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

func TestIssueExportDirectoryReplacedDuringSync(t *testing.T) {
	base := t.TempDir()
	parent := filepath.Join(base, "output")
	moved := filepath.Join(base, "original")
	if err := os.Mkdir(parent, 0700); err != nil {
		t.Fatal(err)
	}
	h, err := Open(parent)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()

	const name = "archive.zip"
	data := []byte("deterministic synthetic archive")
	got, err := publishIssueExport(h, parent, name, data, func() error {
		// Interleave the rename after publication and before receipt validation.
		if err := os.Rename(parent, moved); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(parent, 0700); err != nil {
			t.Fatal(err)
		}
		if err := h.root.Sync(); err != nil {
			t.Fatal(err)
		}
		return nil
	})
	if !errors.Is(err, domain.Changed) || got != (IssueExport{}) {
		t.Fatalf("replaced directory: got %+v, %v; want no receipt and domain.Changed", got, err)
	}
	b, err := os.ReadFile(filepath.Join(moved, name))
	if err != nil || !bytes.Equal(b, data) {
		t.Fatalf("original directory does not contain completed archive: %v", err)
	}
	entries, err := os.ReadDir(parent)
	if err != nil || len(entries) != 0 {
		t.Fatalf("replacement directory must remain empty: %v, %v", entries, err)
	}
}

func TestIssueExportArchiveReplacedDuringSync(t *testing.T) {
	for _, phase := range []string{"sync succeeds", "sync fails"} {
		t.Run(phase, func(t *testing.T) {
			parent := t.TempDir()
			h, err := Open(parent)
			if err != nil {
				t.Fatal(err)
			}
			defer h.Close()

			const name = "archive.zip"
			data := []byte("deterministic synthetic archive")
			replacement := filepath.Join(parent, "fixture")
			// Create a distinct inode before publication, with identical bytes and mode.
			if err := os.WriteFile(replacement, data, 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(replacement, 0600); err != nil {
				t.Fatal(err)
			}
			got, err := publishIssueExport(h, parent, name, data, func() error {
				if err := os.Rename(replacement, filepath.Join(parent, name)); err != nil {
					t.Fatal(err)
				}
				if phase == "sync fails" {
					return errors.New("forced directory sync failure")
				}
				if err := h.root.Sync(); err != nil {
					t.Fatal(err)
				}
				return nil
			})
			if !errors.Is(err, domain.Changed) || got != (IssueExport{}) {
				t.Fatalf("identical archive on a different inode: got %+v, %v; want no receipt and domain.Changed", got, err)
			}
		})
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
