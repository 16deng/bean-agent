//go:build linux || darwin

package qbase

import (
	"bytes"
	"errors"
	"math"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/16deng/bean-agent/internal/domain"
)

func makeSyntheticVault(t *testing.T, withQBaseMarker bool) string {
	t.Helper()
	root := t.TempDir()
	dirs := []string{
		"raw/samples",
		"wiki",
		"domains/finance",
		"works",
		"daily",
		"inbox",
		"assets/blobs/ab",
		"projects/ledger/specs",
	}
	if withQBaseMarker {
		dirs = append(dirs, ".qbase")
	}
	for _, d := range dirs {
		if err := os.MkdirAll(filepath.Join(root, d), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if withQBaseMarker {
		cfg := "protocol: qbase/v0\nname: ledger-vault\n"
		if err := os.WriteFile(filepath.Join(root, ".qbase/config.yaml"), []byte(cfg), 0600); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string]string{
		"wiki/rule.md":                 "# Month Boundaries\n\nUse Asia/Shanghai.\n",
		"raw/samples/march.csv":        "date,amount\n2026-03-01,12.50\n",
		"projects/ledger/README.md":    "# Ledger Project\n",
		"projects/ledger/specs/api.md": "# Spec\n",
		"works/private.md":             "human only draft\n",
	}
	for rel, content := range files {
		if err := os.WriteFile(filepath.Join(root, rel), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestOpenAndInspectQBaseAndPlainVaults(t *testing.T) {
	vaultRoot := makeSyntheticVault(t, true)
	v, err := Open(vaultRoot)
	if err != nil {
		t.Fatalf("Open qbase vault: %v", err)
	}
	defer v.Close()

	if v.Protocol() != ProtocolV0 || v.Name() != "ledger-vault" || v.Identity() == "" {
		t.Fatalf("unexpected vault metadata: proto=%q name=%q id=%q", v.Protocol(), v.Name(), v.Identity())
	}

	report, err := v.Inspect("projects/ledger", "wiki", "wiki/rule.md")
	if err != nil {
		t.Fatalf("Inspect failed: %v", err)
	}
	wantRule := []byte("# Month Boundaries\n\nUse Asia/Shanghai.\n")
	if report.Protocol != ProtocolV0 || report.VaultName != "ledger-vault" ||
		report.ProjectDir != "projects/ledger" || report.OutputDir != "projects/ledger/bean" ||
		report.OutputExists || report.SourceDir != "wiki" || report.Source == nil {
		t.Fatalf("unexpected report: %+v", report)
	}
	if report.Source.RelPath != "wiki/rule.md" ||
		report.Source.SizeBytes != len(wantRule) ||
		report.Source.SHA256 != domain.Hash(wantRule) ||
		!report.Source.ValidUTF8 || !report.Source.WithinNoteLimit {
		t.Fatalf("unexpected source report: %+v", report.Source)
	}

	// Verify inspect did not create projects/ledger/bean on disk.
	if _, err := os.Lstat(filepath.Join(vaultRoot, "projects/ledger/bean")); !os.IsNotExist(err) {
		t.Fatalf("inspect should not create output dir, stat err = %v", err)
	}

	// Single-file source at projects/ledger/README.md is allowed (sibling to projects/ledger/bean).
	readmeReport, err := v.Inspect("projects/ledger", "", "projects/ledger/README.md")
	if err != nil || readmeReport.Source == nil || readmeReport.Source.RelPath != "projects/ledger/README.md" {
		t.Fatalf("Inspect sibling README failed: report=%+v err=%v", readmeReport, err)
	}

	// Sibling source directory projects/ledger/specs is allowed.
	if _, err := v.Inspect("projects/ledger", "projects/ledger/specs", "projects/ledger/specs/api.md"); err != nil {
		t.Fatalf("Inspect sibling source dir failed: %v", err)
	}

	// Plain directory without .qbase marker is recognized as compatible plain mode.
	plainRoot := makeSyntheticVault(t, false)
	pv, err := Open(plainRoot)
	if err != nil {
		t.Fatalf("Open plain vault: %v", err)
	}
	defer pv.Close()
	if pv.Protocol() != ProtocolPlain {
		t.Fatalf("plain protocol = %q, want %q", pv.Protocol(), ProtocolPlain)
	}
}

func TestOpenRejectsInvalidVaultRootsAndUnsafeMarkers(t *testing.T) {
	if _, err := Open("relative/path"); !errors.Is(err, domain.Invalid) {
		t.Fatalf("relative Open err = %v, want domain.Invalid", err)
	}
	missing := filepath.Join(t.TempDir(), "does-not-exist")
	if _, err := Open(missing); !errors.Is(err, domain.Missing) {
		t.Fatalf("missing Open err = %v, want domain.Missing", err)
	} else if strings.Contains(err.Error(), missing) {
		t.Fatalf("missing Open err leaked host path: %v", err)
	}

	fileRoot := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(fileRoot, []byte("not a dir"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(fileRoot); !errors.Is(err, domain.Denied) {
		t.Fatalf("file Open err = %v, want domain.Denied", err)
	} else if strings.Contains(err.Error(), fileRoot) {
		t.Fatalf("file Open err leaked host path: %v", err)
	}

	realVault := makeSyntheticVault(t, true)
	linkRoot := filepath.Join(t.TempDir(), "vault-link")
	if err := os.Symlink(realVault, linkRoot); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(linkRoot); !errors.Is(err, domain.Denied) {
		t.Fatalf("symlink vault root err = %v, want domain.Denied", err)
	}
	if _, err := Open(linkRoot + "/"); !errors.Is(err, domain.Denied) {
		t.Fatalf("symlink vault root with trailing slash err = %v, want domain.Denied", err)
	}

	// Symlink .qbase marker must be rejected.
	badMarkerRoot := makeSyntheticVault(t, false)
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(badMarkerRoot, ".qbase")); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(badMarkerRoot); !errors.Is(err, domain.Denied) {
		t.Fatalf("symlink .qbase marker err = %v, want domain.Denied", err)
	}

	// Symlink .qbase/config.yaml must be rejected.
	badCfgRoot := makeSyntheticVault(t, true)
	cfgPath := filepath.Join(badCfgRoot, ".qbase/config.yaml")
	if err := os.Remove(cfgPath); err != nil {
		t.Fatal(err)
	}
	extCfg := filepath.Join(outside, "cfg.yaml")
	if err := os.WriteFile(extCfg, []byte("protocol: qbase/v0\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(extCfg, cfgPath); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(badCfgRoot); !errors.Is(err, domain.Denied) {
		t.Fatalf("symlink config.yaml err = %v, want domain.Denied", err)
	}
}

func TestBoundaryRejectionsSymlinksHardlinksAndOverlaps(t *testing.T) {
	vaultRoot := makeSyntheticVault(t, true)
	outside := t.TempDir()
	outsideFile := filepath.Join(outside, "secret.md")
	if err := os.WriteFile(outsideFile, []byte("secret\n"), 0600); err != nil {
		t.Fatal(err)
	}

	v, err := Open(vaultRoot)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()

	// 1. Source symlink to outside and to works/ must be denied.
	if err := os.Symlink(outsideFile, filepath.Join(vaultRoot, "wiki/escape.md")); err != nil {
		t.Fatal(err)
	}
	if _, err := v.Inspect("projects/ledger", "", "wiki/escape.md"); !errors.Is(err, domain.Denied) {
		t.Fatalf("symlink source outside err = %v, want domain.Denied", err)
	}
	if err := os.Symlink(filepath.Join(vaultRoot, "works/private.md"), filepath.Join(vaultRoot, "wiki/to-works.md")); err != nil {
		t.Fatal(err)
	}
	if _, err := v.Inspect("projects/ledger", "", "wiki/to-works.md"); !errors.Is(err, domain.Denied) {
		t.Fatalf("symlink source to works err = %v, want domain.Denied", err)
	}

	// 2. Source directory symlink must be denied.
	if err := os.Symlink(filepath.Join(vaultRoot, "works"), filepath.Join(vaultRoot, "wiki/works-link")); err != nil {
		t.Fatal(err)
	}
	if _, err := v.Inspect("projects/ledger", "wiki/works-link", ""); !errors.Is(err, domain.Denied) {
		t.Fatalf("symlink source dir err = %v, want domain.Denied", err)
	}

	// 3. Hardlinked source file (Nlink > 1) must be denied.
	if err := os.Link(filepath.Join(vaultRoot, "works/private.md"), filepath.Join(vaultRoot, "wiki/hardlink.md")); err != nil {
		t.Fatal(err)
	}
	if _, err := v.Inspect("projects/ledger", "", "wiki/hardlink.md"); !errors.Is(err, domain.Denied) {
		t.Fatalf("hardlink source err = %v, want domain.Denied", err)
	}

	// 4. Parent-child and equal source-dir vs output-dir overlaps must be denied.
	if err := os.MkdirAll(filepath.Join(vaultRoot, "projects/ledger/bean/notes"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(vaultRoot, "projects/ledger/bean/notes/out.md"), []byte("generated\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, overlapDir := range []string{
		"projects",
		"projects/ledger",
		"projects/ledger/bean",
		"projects/ledger/bean/notes",
	} {
		if err := v.CheckDisjointDirs(overlapDir, "projects/ledger"); !errors.Is(err, domain.Denied) {
			t.Fatalf("CheckDisjointDirs(%q, projects/ledger) err = %v, want domain.Denied", overlapDir, err)
		}
	}

	// 5. Source file inside output dir must be denied.
	if _, err := v.Inspect("projects/ledger", "", "projects/ledger/bean/notes/out.md"); !errors.Is(err, domain.Denied) {
		t.Fatalf("source inside output dir err = %v, want domain.Denied", err)
	}

	// 6. Source file outside specified source-dir must be denied.
	if _, err := v.Inspect("projects/ledger", "raw/samples", "wiki/rule.md"); !errors.Is(err, domain.Denied) {
		t.Fatalf("source outside source-dir err = %v, want domain.Denied", err)
	}

	// 7. Symlink output dir pointing into works/ must be denied.
	if err := os.MkdirAll(filepath.Join(vaultRoot, "projects/hijack"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(vaultRoot, "works"), filepath.Join(vaultRoot, "projects/hijack/bean")); err != nil {
		t.Fatal(err)
	}
	if _, err := v.Inspect("projects/hijack", "", ""); !errors.Is(err, domain.Denied) {
		t.Fatalf("symlink output dir inspect err = %v, want domain.Denied", err)
	}
	if _, err := v.PublishOutput("projects/hijack", "notes", "x.md", []byte("hi\n"), 1024); !errors.Is(err, domain.Denied) {
		t.Fatalf("symlink output dir publish err = %v, want domain.Denied", err)
	}

	// 8. Oversized (>8192B) and NUL source files report accurate metadata and respect ReadSource limits.
	big := []byte(strings.Repeat("x", domain.MaxProjectMarkdownBytes+10))
	if err := os.WriteFile(filepath.Join(vaultRoot, "wiki/big.md"), big, 0600); err != nil {
		t.Fatal(err)
	}
	bigRep, err := v.Inspect("projects/ledger", "", "wiki/big.md")
	if err != nil || bigRep.Source == nil || !bigRep.Source.ValidUTF8 || bigRep.Source.WithinNoteLimit {
		t.Fatalf("big source inspect unexpected: %+v err=%v", bigRep, err)
	}
	if _, err := v.ReadSource("wiki/big.md", "projects/ledger", domain.MaxProjectMarkdownBytes); !errors.Is(err, domain.Invalid) {
		t.Fatalf("ReadSource oversize err = %v, want domain.Invalid", err)
	}

	nulBytes := []byte("hello\x00world")
	if err := os.WriteFile(filepath.Join(vaultRoot, "raw/samples/bin.dat"), nulBytes, 0600); err != nil {
		t.Fatal(err)
	}
	nulRep, err := v.Inspect("projects/ledger", "", "raw/samples/bin.dat")
	if err != nil || nulRep.Source == nil || nulRep.Source.ValidUTF8 || nulRep.Source.WithinNoteLimit {
		t.Fatalf("NUL source inspect unexpected: %+v err=%v", nulRep, err)
	}
}

func TestPublishOutputExclusiveIdempotentAndConflictPreserving(t *testing.T) {
	vaultRoot := makeSyntheticVault(t, true)
	v, err := Open(vaultRoot)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()

	body := []byte("# Accepted Note\n\nVerified.\n")
	wantHash := domain.Hash(body)

	// 1. First write succeeds exclusively.
	r1, err := v.PublishOutput("projects/ledger", "notes", "delivery_1.md", body, domain.MaxCheckpoint)
	if err != nil {
		t.Fatalf("first PublishOutput: %v", err)
	}
	if r1.RelPath != "projects/ledger/bean/notes/delivery_1.md" || r1.SHA256 != wantHash || r1.State != "written" || r1.Fallback {
		t.Fatalf("unexpected first receipt: %+v", r1)
	}

	// 2. Repeat identical write is idempotent.
	r2, err := v.PublishOutput("projects/ledger", "notes", "delivery_1.md", body, domain.MaxCheckpoint)
	if err != nil {
		t.Fatalf("idempotent PublishOutput: %v", err)
	}
	if r2.RelPath != r1.RelPath || r2.State != "existing" || r2.Fallback {
		t.Fatalf("unexpected idempotent receipt: %+v", r2)
	}

	// 3. User edits the file; publishing new content preserves user file and uses deterministic fallback.
	userEdit := []byte("# My Manual Notes\n\nKeep me.\n")
	primaryAbs := filepath.Join(vaultRoot, "projects/ledger/bean/notes/delivery_1.md")
	if err := os.WriteFile(primaryAbs, userEdit, 0600); err != nil {
		t.Fatal(err)
	}
	r3, err := v.PublishOutput("projects/ledger", "notes", "delivery_1.md", body, domain.MaxCheckpoint)
	if err != nil {
		t.Fatalf("fallback PublishOutput: %v", err)
	}
	wantBackupName := "delivery_1-bean-" + wantHash[:8] + ".md"
	wantBackupRel := "projects/ledger/bean/notes/" + wantBackupName
	if r3.RelPath != wantBackupRel || r3.State != "written" || !r3.Fallback {
		t.Fatalf("unexpected fallback receipt: %+v", r3)
	}
	gotUser, err := os.ReadFile(primaryAbs)
	if err != nil || !bytes.Equal(gotUser, userEdit) {
		t.Fatalf("primary user edit was modified: %q err=%v", gotUser, err)
	}
	gotBackup, err := os.ReadFile(filepath.Join(vaultRoot, wantBackupRel))
	if err != nil || !bytes.Equal(gotBackup, body) {
		t.Fatalf("backup content mismatch: %q err=%v", gotBackup, err)
	}

	// 4. Repeat publish matches fallback idempotently.
	r4, err := v.PublishOutput("projects/ledger", "notes", "delivery_1.md", body, domain.MaxCheckpoint)
	if err != nil || r4.RelPath != wantBackupRel || r4.State != "existing" || !r4.Fallback {
		t.Fatalf("idempotent fallback receipt = %+v err=%v", r4, err)
	}

	// 5. User also edits the fallback file -> both preserved, ErrFileConflict returned.
	backupEdit := []byte("# Edited Backup\n")
	if err := os.WriteFile(filepath.Join(vaultRoot, wantBackupRel), backupEdit, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := v.PublishOutput("projects/ledger", "notes", "delivery_1.md", body, domain.MaxCheckpoint); !errors.Is(err, ErrFileConflict) {
		t.Fatalf("double conflict err = %v, want ErrFileConflict", err)
	}
	if got, _ := os.ReadFile(primaryAbs); !bytes.Equal(got, userEdit) {
		t.Fatalf("primary file altered on double conflict")
	}
	if got, _ := os.ReadFile(filepath.Join(vaultRoot, wantBackupRel)); !bytes.Equal(got, backupEdit) {
		t.Fatalf("backup file altered on double conflict")
	}

	// 6. Symlink at target filename is denied instead of treated as benign conflict.
	symTarget := filepath.Join(vaultRoot, "projects/ledger/bean/notes/symlinked.md")
	if err := os.Symlink(filepath.Join(vaultRoot, "works/private.md"), symTarget); err != nil {
		t.Fatal(err)
	}
	if _, err := v.PublishOutput("projects/ledger", "notes", "symlinked.md", body, domain.MaxCheckpoint); !errors.Is(err, domain.Denied) {
		t.Fatalf("symlink target publish err = %v, want domain.Denied", err)
	}

	// 7. Oversized maxBytes (including math.MaxInt) is rejected before writing any file.
	for _, badLimit := range []int{0, -1, MaxInspectSourceBytes + 1, math.MaxInt} {
		if _, err := v.PublishOutput("projects/ledger", "notes", "overflow.md", body, badLimit); !errors.Is(err, domain.Invalid) {
			t.Fatalf("PublishOutput(maxBytes=%d) err = %v, want domain.Invalid", badLimit, err)
		}
	}
	if _, err := os.Lstat(filepath.Join(vaultRoot, "projects/ledger/bean/notes/overflow.md")); !os.IsNotExist(err) {
		t.Fatalf("rejected PublishOutput left orphan file on disk: %v", err)
	}
}

func TestReadBoundedOverflowGuardAndSpecialFiles(t *testing.T) {
	vaultRoot := makeSyntheticVault(t, true)
	f, err := os.Open(filepath.Join(vaultRoot, "wiki/rule.md"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for _, bad := range []int{0, -5, math.MaxInt} {
		if _, err := readBounded(f, bad); !errors.Is(err, domain.Invalid) {
			t.Fatalf("readBounded(%d) err = %v, want domain.Invalid", bad, err)
		}
	}

	v, err := Open(vaultRoot)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()

	// Unix domain socket in source path must be classified as domain.Denied.
	// Bind with a short relative name so long macOS $TMPDIR paths never exceed sun_path limits.
	t.Chdir(filepath.Join(vaultRoot, "wiki"))
	ln, err := net.Listen("unix", "sock.md")
	if err != nil {
		t.Fatalf("listen unix socket: %v", err)
	}
	defer ln.Close()
	if _, err := v.Inspect("projects/ledger", "", "wiki/sock.md"); !errors.Is(err, domain.Denied) {
		t.Fatalf("unix socket source err = %v, want domain.Denied", err)
	}
}

func TestPhysicalOverlapHelpers(t *testing.T) {
	root := dirNode{dev: 1, ino: 1, rel: "."}
	proj := dirNode{dev: 1, ino: 10, rel: "projects"}
	ledger := dirNode{dev: 1, ino: 20, rel: "projects/ledger"}
	beanDir := dirNode{dev: 1, ino: 30, rel: "projects/ledger/bean"}
	specs := dirNode{dev: 1, ino: 40, rel: "projects/ledger/specs"}
	aliasToBean := dirNode{dev: 1, ino: 30, rel: "raw/alias"}
	aliasToLedger := dirNode{dev: 1, ino: 20, rel: "raw/mirror"}

	outNodes := []dirNode{root, proj, ledger, beanDir}

	// Same physical directory (different lexical path, same dev:ino).
	if !hasPhysicalOverlap([]dirNode{root, aliasToBean}, outNodes, true) {
		t.Fatal("expected overlap for same dev:ino")
	}
	// Source dir is physical ancestor of output dir.
	if !hasPhysicalOverlap([]dirNode{root, aliasToLedger}, outNodes, false) {
		t.Fatal("expected overlap when source is physical ancestor of output")
	}
	// Output dir is physical ancestor of source dir.
	if !hasPhysicalOverlap([]dirNode{root, aliasToBean, {dev: 1, ino: 31, rel: "raw/alias/sub"}}, outNodes, true) {
		t.Fatal("expected overlap when output is physical ancestor of source")
	}
	// Disjoint sibling directories do not overlap.
	if hasPhysicalOverlap([]dirNode{root, proj, ledger, specs}, outNodes, true) {
		t.Fatal("unexpected overlap for disjoint sibling directories")
	}

	// File parent inside physical output directory.
	if !hasFileInOutput([]dirNode{root, aliasToBean}, outNodes, true) {
		t.Fatal("expected file in physical output dir to be detected")
	}
	// Sibling file in projects/ledger/README.md (parent is ledger, not bean).
	if hasFileInOutput([]dirNode{root, proj, ledger}, outNodes, true) {
		t.Fatal("unexpected detection for sibling file outside output dir")
	}
}
