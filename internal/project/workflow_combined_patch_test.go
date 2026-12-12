//go:build linux || darwin

package project

import (
	"bytes"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/16deng/bean-agent/internal/domain"
)

func TestWithWorkflowCombinedCheckoutKeepsTheSourceUntouched(t *testing.T) {
	root := t.TempDir()
	registrationGit(t, root, "init", "--template=", "-q")
	writeWorkflowAssemblyFile(t, root, "README.md", []byte("approved base\n"))
	writeWorkflowAssemblyFile(t, root, "deleted.txt", []byte("delete in patch\n"))
	writeWorkflowAssemblyFile(t, root, ".gitattributes", []byte("*.txt text eol=crlf\nidentity.txt ident\n"))
	writeWorkflowAssemblyFile(t, root, "nested/exact.txt", []byte("approved LF\n"))
	writeWorkflowAssemblyFile(t, root, "identity.txt", []byte("$Id$\n"))
	registrationGit(t, root, "add", "--", ".")
	registrationCommit(t, root)
	base := strings.TrimSpace(registrationGit(t, root, "rev-parse", "HEAD"))
	finalBytes := []byte{0, 216, 64, 10, 0}
	writeWorkflowAssemblyFile(t, root, "files/composed.bin", finalBytes)
	registrationGit(t, root, "rm", "--", "deleted.txt")
	registrationGit(t, root, "add", "--", "files")
	patch := workflowAssemblyPatch(t, root, base, "deleted.txt", "files")
	writeWorkflowAssemblyFile(t, root, "README.md", []byte("uncommitted user edits\n"))
	writeWorkflowAssemblyFile(t, root, "user.txt", []byte("unselected bytes\n"))
	before := workflowAssemblySnapshot(t, root)
	t.Setenv("TMPDIR", t.TempDir())

	var checkout string
	use := func(dir string) error {
		checkout = dir
		for name, expected := range map[string][]byte{
			".git": {}, "README.md": []byte("approved base\n"), "files/composed.bin": finalBytes,
			"nested/exact.txt": []byte("approved LF\n"), "identity.txt": []byte("$Id$\n"),
		} {
			if got, err := os.ReadFile(filepath.Join(dir, name)); err != nil || !bytes.Equal(got, expected) {
				t.Fatalf("materialized %s: %q (%v)", name, got, err)
			}
		}
		for _, name := range []string{"deleted.txt", "user.txt"} {
			if _, err := os.Lstat(filepath.Join(dir, name)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("unexpected checkout path %s (%v)", name, err)
			}
		}
		return nil
	}
	combined, err := WithWorkflowCombinedCheckout(t.Context(), root, base, []WorkflowPatchInput{patch}, use)
	if expected, plainErr := CombineWorkflowPatches(t.Context(), root, base, []WorkflowPatchInput{patch}); err != nil || plainErr != nil || combined != expected || checkout == "" {
		t.Fatalf("checkout changed combined patch: %v (%v)", err, plainErr)
	}
	if _, err := os.Lstat(checkout); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("checkout persisted after success: %v", err)
	}
	failed := errors.New("fixture check could not run")
	if result, err := WithWorkflowCombinedCheckout(t.Context(), root, base, []WorkflowPatchInput{patch}, func(dir string) error {
		checkout = dir
		return failed
	}); err != failed || result != (WorkflowCombinedPatch{}) {
		t.Fatalf("checkout callback error returned %+v (%v)", result, err)
	}
	if _, err := os.Lstat(checkout); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("checkout persisted after callback error: %v", err)
	}
	patch.SHA256 = strings.Repeat("f", 64)
	if result, err := WithWorkflowCombinedCheckout(t.Context(), root, base, []WorkflowPatchInput{patch}, func(string) error {
		t.Fatal("unverified patch reached the checkout callback")
		return nil
	}); err != domain.BadArtifact || result != (WorkflowCombinedPatch{}) {
		t.Fatalf("unverified patch returned %+v (%v)", result, err)
	}
	requireWorkflowAssemblyUnchanged(t, root, before)
}

func writeWorkflowAssemblyFile(t *testing.T, root, name string, body []byte) {
	t.Helper()
	file := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, body, 0600); err != nil {
		t.Fatal(err)
	}
}

func workflowAssemblyPatch(t *testing.T, root, base string, scope ...string) WorkflowPatchInput {
	t.Helper()
	raw := workflowAssemblyDiff(t, root, base)
	return WorkflowPatchInput{Text: raw, SHA256: domain.Hash([]byte(raw)), WritePaths: scope}
}

func workflowAssemblyDiff(t *testing.T, root, base string, options ...string) string {
	t.Helper()
	args := append([]string{"diff", "--cached", "--binary", "--full-index", "--no-ext-diff", "--no-textconv"}, options...)
	raw, err := gitWTRunContext(t.Context(), root, "", nil, append(args, base, "--")...)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

type workflowAssemblyFile struct {
	mode    fs.FileMode
	modTime time.Time
	content string
}

func workflowAssemblySnapshot(t *testing.T, root string) map[string]workflowAssemblyFile {
	t.Helper()
	files := make(map[string]workflowAssemblyFile)
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		file := workflowAssemblyFile{mode: info.Mode(), modTime: info.ModTime()}
		switch {
		case info.Mode().IsRegular():
			body, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			file.content = string(body)
		case info.Mode()&os.ModeSymlink != 0:
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			file.content = target
		}
		files[path] = file
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func requireWorkflowAssemblyUnchanged(t *testing.T, root string, before map[string]workflowAssemblyFile) {
	t.Helper()
	after := workflowAssemblySnapshot(t, root)
	if maps.Equal(before, after) {
		return
	}
	for name, old := range before {
		if current, ok := after[name]; !ok || current != old {
			t.Errorf("changed source entry %s", name)
		}
	}
	for name := range after {
		if _, ok := before[name]; !ok {
			t.Errorf("created source entry %s", name)
		}
	}
}

func requireWorkflowAssemblyFault(t *testing.T, root, base string, inputs []WorkflowPatchInput, want domain.Fault) {
	t.Helper()
	if patch, err := CombineWorkflowPatches(t.Context(), root, base, inputs); err != want || patch != (WorkflowCombinedPatch{}) {
		t.Fatalf("combined patch returned %d bytes and %v, want an empty result and %v", len(patch.Text), err, want)
	}
}

func TestCombineWorkflowPatchesPreservesSourceAndOrderedBytes(t *testing.T) {
	root := filepath.Join(t.TempDir(), "source repo: fixture")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	registrationGit(t, root, "init", "--template=", "-q")
	writeWorkflowAssemblyFile(t, root, "other.txt", []byte("initial\n"))
	registrationGit(t, root, "add", "--", ".")
	registrationCommit(t, root)
	writeWorkflowAssemblyFile(t, root, ".gitattributes", []byte("docs/*.md diff=probe filter=probe\nassets/*.bin -diff\n"))
	writeWorkflowAssemblyFile(t, root, "docs/guide.md", []byte("original\n"))
	writeWorkflowAssemblyFile(t, root, "assets/payload.bin", []byte{0, 1, 2, 255})
	registrationGit(t, root, "add", "--", ".")
	registrationCommit(t, root)
	base := strings.TrimSpace(registrationGit(t, root, "rev-parse", "HEAD"))

	writeWorkflowAssemblyFile(t, root, "docs/guide.md", []byte("middle\n"))
	registrationGit(t, root, "add", "--", "docs")
	first := workflowAssemblyPatch(t, root, base, "docs")
	registrationCommit(t, root)
	middle := strings.TrimSpace(registrationGit(t, root, "rev-parse", "HEAD"))

	finalBinary := []byte{0, 255, 67, 6, 52, 0}
	writeWorkflowAssemblyFile(t, root, "docs/guide.md", []byte("final\n"))
	writeWorkflowAssemblyFile(t, root, "assets/payload.bin", finalBinary)
	registrationGit(t, root, "add", "--", "docs", "assets")
	second := workflowAssemblyPatch(t, root, middle, "docs", "assets/payload.bin")
	registrationCommit(t, root)
	wantTree := strings.TrimSpace(registrationGit(t, root, "rev-parse", "HEAD^{tree}"))
	registrationGit(t, root, "gc")

	writeWorkflowAssemblyFile(t, root, "other.txt", []byte("staged bytes\n"))
	registrationGit(t, root, "add", "--", "other.txt")
	writeWorkflowAssemblyFile(t, root, "other.txt", []byte("unstaged bytes\n"))
	writeWorkflowAssemblyFile(t, root, "docs/guide.md", []byte("dirty guide\n"))
	writeWorkflowAssemblyFile(t, root, "untracked.txt", []byte("untracked bytes\n"))

	canaries := t.TempDir()
	probe := filepath.Join(canaries, "run-probe")
	marker := filepath.Join(canaries, "ran")
	writeWorkflowAssemblyFile(t, canaries, "run-probe", []byte("#!/bin/sh\nprintf ran > '"+marker+"'\nexit 1\n"))
	if err := os.Chmod(probe, 0700); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"diff.external", "diff.probe.command", "diff.probe.textconv", "filter.probe.clean", "filter.probe.smudge"} {
		registrationGit(t, root, "config", "--local", key, probe)
	}
	registrationGit(t, root, "config", "--local", "filter.probe.required", "true")
	registrationGit(t, root, "config", "--local", "core.hooksPath", canaries)
	writeWorkflowAssemblyFile(t, canaries, "post-index-change", []byte("#!/bin/sh\nexec '"+probe+"'\n"))
	if err := os.Chmod(filepath.Join(canaries, "post-index-change"), 0700); err != nil {
		t.Fatal(err)
	}
	before := workflowAssemblySnapshot(t, root)
	t.Setenv("TMPDIR", t.TempDir())
	t.Setenv("GIT_INDEX_FILE", filepath.Join(root, ".git", "index"))
	t.Setenv("GIT_OBJECT_DIRECTORY", filepath.Join(root, ".git", "objects"))
	t.Setenv("GIT_EXTERNAL_DIFF", probe)
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "diff.external")
	t.Setenv("GIT_CONFIG_VALUE_0", probe)

	combined, err := CombineWorkflowPatches(t.Context(), root, base, []WorkflowPatchInput{first, second})
	if err != nil || combined.SHA256 != domain.Hash([]byte(combined.Text)) ||
		!strings.Contains(combined.Text, "GIT binary patch") || !strings.Contains(combined.Text, "+final\n") ||
		strings.Contains(combined.Text, "+middle\n") || strings.Contains(combined.Text, "other.txt") {
		t.Fatalf("incorrect patch combination (%v)", err)
	}
	if repeated, err := CombineWorkflowPatches(t.Context(), root, base, []WorkflowPatchInput{first, second}); err != nil || repeated != combined {
		t.Fatalf("repeated assembly returned different bytes (%v)", err)
	}
	requireWorkflowAssemblyFault(t, root, base, []WorkflowPatchInput{second, first}, domain.BadArtifact)
	requireWorkflowAssemblyFault(t, root, base, []WorkflowPatchInput{first, first}, domain.BadArtifact)
	forged := second
	forged.SHA256 = first.SHA256
	requireWorkflowAssemblyFault(t, root, base, []WorkflowPatchInput{first, forged}, domain.BadArtifact)
	requireWorkflowAssemblyUnchanged(t, root, before)
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("a source Git config or hook executed: %v", err)
	}
	if entries, err := os.ReadDir(os.TempDir()); err != nil || len(entries) != 0 {
		t.Fatalf("assembly retained temporary files: %v (%v)", entries, err)
	}

	replay := t.TempDir()
	registrationGit(t, replay, "init", "--template=", "-q")
	if err := os.CopyFS(filepath.Join(replay, ".git", "objects"), os.DirFS(filepath.Join(root, ".git", "objects"))); err != nil {
		t.Fatal(err)
	}
	registrationGit(t, replay, "checkout", "--detach", base)
	if _, err := gitWTRunContext(t.Context(), replay, "", []byte(combined.Text), "apply", "--index", "-p1", "-"); err != nil {
		t.Fatal(err)
	}
	if tree := strings.TrimSpace(registrationGit(t, replay, "write-tree")); tree != wantTree {
		t.Fatalf("combined patch replay produced tree %s, want %s", tree, wantTree)
	}
	requireWorkflowAssemblyUnchanged(t, root, before)
}

func TestCombineWorkflowPatchesChecksScopeAndExactCommit(t *testing.T) {
	root := t.TempDir()
	registrationGit(t, root, "init", "--template=", "-q")
	writeWorkflowAssemblyFile(t, root, "outside.txt", []byte("rename source\n"))
	if err := os.Mkdir(filepath.Join(root, "allowed"), 0700); err != nil {
		t.Fatal(err)
	}
	registrationGit(t, root, "add", "--", ".")
	registrationCommit(t, root)
	base := strings.TrimSpace(registrationGit(t, root, "rev-parse", "HEAD"))
	blob := strings.TrimSpace(registrationGit(t, root, "rev-parse", "HEAD:outside.txt"))
	registrationGit(t, root, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "tag", "-a", "approved-looking", "-m", "tag fixture")
	tag := strings.TrimSpace(registrationGit(t, root, "rev-parse", "approved-looking"))
	registrationGit(t, root, "mv", "--", "outside.txt", "allowed/new name.txt")
	raw := workflowAssemblyDiff(t, root, base, "-M")
	input := WorkflowPatchInput{Text: raw, SHA256: domain.Hash([]byte(raw)), WritePaths: []string{"allowed"}}
	before := workflowAssemblySnapshot(t, root)

	requireWorkflowAssemblyFault(t, root, base, []WorkflowPatchInput{input}, domain.Denied)
	input.WritePaths = append(input.WritePaths, "outside.txt")
	if got, err := CombineWorkflowPatches(t.Context(), root, base, []WorkflowPatchInput{input}); err != nil || got.Text == "" {
		t.Fatalf("approved rename: %v", err)
	}
	for _, oid := range []string{blob, tag, strings.Repeat("a", len(base))} {
		requireWorkflowAssemblyFault(t, root, oid, []WorkflowPatchInput{input}, domain.BadArtifact)
	}
	requireWorkflowAssemblyFault(t, root, base[:7], []WorkflowPatchInput{input}, domain.Invalid)
	requireWorkflowAssemblyFault(t, root, "HEAD", []WorkflowPatchInput{input}, domain.Invalid)
	requireWorkflowAssemblyFault(t, filepath.Join(root, "allowed"), base, []WorkflowPatchInput{input}, domain.Invalid)
	empty := WorkflowPatchInput{SHA256: domain.Hash(nil)}
	if got, err := CombineWorkflowPatches(t.Context(), root, base, []WorkflowPatchInput{empty}); err != nil ||
		got != (WorkflowCombinedPatch{SHA256: empty.SHA256}) {
		t.Fatalf("empty patch: %+v (%v)", got, err)
	}
	t.Setenv("TMPDIR", filepath.Join(root, "allowed"))
	requireWorkflowAssemblyFault(t, root, base, []WorkflowPatchInput{input}, domain.Denied)
	requireWorkflowAssemblyUnchanged(t, root, before)
}

func TestCombineWorkflowPatchesReadsLinkedSHA256Objects(t *testing.T) {
	root := t.TempDir()
	registrationGit(t, root, "init", "--template=", "--object-format=sha256", "-q")
	writeWorkflowAssemblyFile(t, root, "guide.txt", []byte("previous guide\n"))
	registrationGit(t, root, "add", "--", ".")
	registrationCommit(t, root)
	base := strings.TrimSpace(registrationGit(t, root, "rev-parse", "HEAD"))
	linked := filepath.Join(t.TempDir(), "linked")
	registrationGit(t, root, "worktree", "add", "--detach", linked, base)
	writeWorkflowAssemblyFile(t, linked, "guide.txt", []byte("next guide\n"))
	registrationGit(t, linked, "add", "--", "guide.txt")
	input := workflowAssemblyPatch(t, linked, base, "guide.txt")
	mainBefore, linkedBefore := workflowAssemblySnapshot(t, root), workflowAssemblySnapshot(t, linked)
	got, err := CombineWorkflowPatches(t.Context(), linked, base, []WorkflowPatchInput{input})
	if err != nil || !strings.Contains(got.Text, "+next guide\n") || got.SHA256 != domain.Hash([]byte(got.Text)) {
		t.Fatalf("linked SHA-256 assembly: %+v (%v)", got, err)
	}
	requireWorkflowAssemblyUnchanged(t, root, mainBefore)
	requireWorkflowAssemblyUnchanged(t, linked, linkedBefore)
}

func TestCombineWorkflowPatchesChecksNestedAlternateBeforeScratch(t *testing.T) {
	source, middle := t.TempDir(), t.TempDir()
	pool := filepath.Join(t.TempDir(), "shared pool\nquoted")
	if err := os.Mkdir(pool, 0700); err != nil {
		t.Fatal(err)
	}
	for _, root := range []string{source, middle, pool} {
		registrationGit(t, root, "init", "--template=", "-q")
	}
	writeWorkflowAssemblyFile(t, pool, "guide.txt", []byte("original guide\n"))
	registrationGit(t, pool, "add", "--", "guide.txt")
	base := registrationCommit(t, pool)
	writeWorkflowAssemblyFile(t, pool, "guide.txt", []byte("next guide\n"))
	registrationGit(t, pool, "add", "--", "guide.txt")
	patch := workflowAssemblyPatch(t, pool, base, "guide.txt")
	poolObjects := filepath.Join(pool, ".git", "objects")
	alias := filepath.Join(middle, "pool-link")
	if err := os.Symlink(poolObjects, alias); err != nil {
		t.Fatal(err)
	}
	writeWorkflowAssemblyFile(t, middle, ".git/objects/info/alternates", []byte("../../pool-link\n"))
	writeWorkflowAssemblyFile(t, source, ".git/objects/info/alternates", []byte(filepath.Join(middle, ".git", "objects")+"\n"))
	sourceBefore, middleBefore, poolBefore := workflowAssemblySnapshot(t, source), workflowAssemblySnapshot(t, middle), workflowAssemblySnapshot(t, pool)
	got, err := CombineWorkflowPatches(t.Context(), source, base, []WorkflowPatchInput{patch})
	if err != nil || !strings.Contains(got.Text, "+next guide\n") || got.SHA256 != domain.Hash([]byte(got.Text)) {
		t.Fatalf("nested alternate assembly: %+v (%v)", got, err)
	}
	t.Setenv("TMPDIR", alias)
	requireWorkflowAssemblyFault(t, source, base, []WorkflowPatchInput{patch}, domain.Denied)
	requireWorkflowAssemblyUnchanged(t, source, sourceBefore)
	requireWorkflowAssemblyUnchanged(t, middle, middleBefore)
	requireWorkflowAssemblyUnchanged(t, pool, poolBefore)

	t.Setenv("TMPDIR", t.TempDir())
	writeWorkflowAssemblyFile(t, middle, ".git/objects/info/alternates", []byte("../../pool-link\n../../missing-objects\n"))
	requireWorkflowAssemblyFault(t, source, base, []WorkflowPatchInput{patch}, domain.Unavailable)
	if entries, err := os.ReadDir(os.TempDir()); err != nil || len(entries) != 0 {
		t.Fatalf("assembly retained temporary files after unresolved alternate: %v (%v)", entries, err)
	}
}
