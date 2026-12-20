//go:build linux || darwin

package qbase

import (
	"bytes"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/16deng/bean-agent/internal/domain"
)

func TestSliceUTF8Range(t *testing.T) {
	full := []byte("前缀：月初归入本月。\n\n主体段落内容。\n")
	whole, err := SliceUTF8Range(full, nil)
	if err != nil || !bytes.Equal(whole, full) {
		t.Fatalf("whole slice = (%q, %v)", whole, err)
	}

	// Valid multi-byte UTF-8 rune boundary slice: "月初归入本月。"
	prefix := "前缀："
	target := "月初归入本月。"
	start := len(prefix)
	end := start + len(target)
	excerpt, err := SliceUTF8Range(full, &[2]int{start, end})
	if err != nil || string(excerpt) != target {
		t.Fatalf("valid UTF-8 slice = (%q, %v), want %q", excerpt, err, target)
	}

	// Splitting inside a 3-byte Chinese rune must be rejected at either start or end.
	if _, err := SliceUTF8Range(full, &[2]int{start + 1, end}); !errors.Is(err, domain.Invalid) {
		t.Fatalf("mid-rune start err = %v, want domain.Invalid", err)
	}
	if _, err := SliceUTF8Range(full, &[2]int{start, end - 1}); !errors.Is(err, domain.Invalid) {
		t.Fatalf("mid-rune end err = %v, want domain.Invalid", err)
	}

	// Oversized file rejected when byteRange is nil, allowed when sliced within 8192 bytes.
	big := append([]byte("# Big\n\n"), bytes.Repeat([]byte("a"), domain.MaxProjectMarkdownBytes)...)
	if _, err := SliceUTF8Range(big, nil); !errors.Is(err, domain.Invalid) {
		t.Fatalf("oversized whole file err = %v, want domain.Invalid", err)
	}
	part, err := SliceUTF8Range(big, &[2]int{0, 128})
	if err != nil || len(part) != 128 {
		t.Fatalf("sliced big file = (%d bytes, %v)", len(part), err)
	}

	// Blank, NUL, invalid UTF-8, and out-of-bounds slices rejected.
	if _, err := SliceUTF8Range([]byte("   \r\n\t "), nil); !errors.Is(err, domain.Invalid) {
		t.Fatalf("blank err = %v, want domain.Invalid", err)
	}
	if _, err := SliceUTF8Range([]byte("abc\x00def"), nil); !errors.Is(err, domain.Invalid) {
		t.Fatalf("NUL err = %v, want domain.Invalid", err)
	}
	if _, err := SliceUTF8Range([]byte{0xff, 0xfe, 'a'}, nil); !errors.Is(err, domain.Invalid) {
		t.Fatalf("invalid UTF-8 err = %v, want domain.Invalid", err)
	}
	if _, err := SliceUTF8Range(full, &[2]int{0, len(full) + 1}); !errors.Is(err, domain.Invalid) {
		t.Fatalf("out-of-bounds err = %v, want domain.Invalid", err)
	}
}

func TestVaultPrepareNoteImport(t *testing.T) {
	vaultRoot := makeSyntheticVault(t, true)
	v, err := Open(vaultRoot)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()

	wantRule := []byte("# Month Boundaries\n\nUse Asia/Shanghai.\n")
	req, err := v.PrepareNoteImport("month-rules", 0, "wiki/rule.md", "", nil)
	if err != nil {
		t.Fatalf("PrepareNoteImport whole file: %v", err)
	}
	if *req.Expected != 0 || req.Digest != domain.Hash(wantRule) || !bytes.Equal(req.Content, wantRule) {
		t.Fatalf("unexpected save payload: %+v", req.ProjectMarkdownSave)
	}
	if req.Source.Kind != domain.QBaseFileSourceKind || req.Source.VaultName != "ledger-vault" ||
		req.Source.RelPath != "wiki/rule.md" || req.Source.SourceSHA256 != domain.Hash(wantRule) ||
		req.Source.RangeBytes != nil {
		t.Fatalf("unexpected source metadata: %+v", req.Source)
	}

	// Large file (>8192 bytes) rejected without range, accepted with UTF-8 byte range.
	bigContent := "# 规则手册\n\n" + strings.Repeat("甲乙丙", 1000) + "\n"
	if len(bigContent) <= domain.MaxProjectMarkdownBytes {
		t.Fatal("fixture must exceed 8192 bytes")
	}
	if err := os.WriteFile(filepath.Join(vaultRoot, "domains/finance/handbook.md"), []byte(bigContent), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := v.PrepareNoteImport("handbook", 0, "domains/finance/handbook.md", "", nil); !errors.Is(err, domain.Invalid) {
		t.Fatalf("oversized whole PrepareNoteImport err = %v, want domain.Invalid", err)
	}
	sliceEnd := len("# 规则手册\n\n") + len("甲乙丙")*5
	slicedReq, err := v.PrepareNoteImport("handbook", 0, "domains/finance/handbook.md", "projects/ledger", &[2]int{0, sliceEnd})
	if err != nil {
		t.Fatalf("sliced PrepareNoteImport: %v", err)
	}
	if slicedReq.Source.SourceSHA256 != domain.Hash([]byte(bigContent)) ||
		slicedReq.Digest != domain.Hash([]byte(bigContent[:sliceEnd])) ||
		slicedReq.Source.RangeBytes == nil || *slicedReq.Source.RangeBytes != (domain.QBaseByteRange{0, sliceEnd}) {
		t.Fatalf("unexpected sliced import: %+v", slicedReq)
	}

	// Forbidden roots, symlinks, hardlinks, unix socket, and files inside project output dir are denied.
	for _, bad := range []string{"works/private.md", "daily/today.md", "inbox/todo.md", ".qbase/config.yaml", "assets/blobs/ab/x.md"} {
		if _, err := v.PrepareNoteImport("rules", 0, bad, "", nil); !errors.Is(err, domain.Denied) {
			t.Fatalf("PrepareNoteImport(%q) err = %v, want domain.Denied", bad, err)
		}
	}
	if err := os.Symlink(filepath.Join(vaultRoot, "works/private.md"), filepath.Join(vaultRoot, "wiki/sym.md")); err != nil {
		t.Fatal(err)
	}
	if _, err := v.PrepareNoteImport("rules", 0, "wiki/sym.md", "", nil); !errors.Is(err, domain.Denied) {
		t.Fatalf("symlink source err = %v, want domain.Denied", err)
	}
	if err := os.Link(filepath.Join(vaultRoot, "works/private.md"), filepath.Join(vaultRoot, "wiki/hard.md")); err != nil {
		t.Fatal(err)
	}
	if _, err := v.PrepareNoteImport("rules", 0, "wiki/hard.md", "", nil); !errors.Is(err, domain.Denied) {
		t.Fatalf("hardlink source err = %v, want domain.Denied", err)
	}
	if err := os.MkdirAll(filepath.Join(vaultRoot, "projects/ledger/bean/notes"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(vaultRoot, "projects/ledger/bean/notes/out.md"), []byte("# Output\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := v.PrepareNoteImport("rules", 0, "projects/ledger/bean/notes/out.md", "projects/ledger", nil); !errors.Is(err, domain.Denied) {
		t.Fatalf("source inside output dir err = %v, want domain.Denied", err)
	}

	// Unix socket (bound via short relative name for macOS sun_path safety).
	t.Chdir(filepath.Join(vaultRoot, "wiki"))
	ln, err := net.Listen("unix", "imp.sock")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	if _, err := v.PrepareNoteImport("rules", 0, "wiki/imp.sock", "", nil); !errors.Is(err, domain.Denied) {
		t.Fatalf("unix socket import err = %v, want domain.Denied", err)
	}
}
