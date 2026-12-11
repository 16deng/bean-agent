//go:build linux || darwin

package project

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestPrepareGitWorktree(t *testing.T) {
	const gitPath = "/usr/bin/git"
	if _, err := os.Stat(gitPath); errors.Is(err, os.ErrNotExist) {
		t.Skip("system Git is missing")
	} else if err != nil {
		t.Fatal(err)
	}

	root := t.TempDir()
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	gitCommand := func(dir string, args ...string) *exec.Cmd {
		flags := []string{"-c", "core.hooksPath=/dev/null", "-c", "protocol.allow=never"}
		cmd := exec.Command(gitPath, append(flags, args...)...)
		cmd.Dir = dir
		cmd.Env = []string{"PATH=/usr/bin:/bin", "LC_ALL=C", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0"}
		return cmd
	}
	git := func(dir string, args ...string) []byte {
		t.Helper()
		out, err := gitCommand(dir, args...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %q in %q: %v\n%s", args, dir, err, out)
		}
		return out
	}
	write := func(path string, data []byte) {
		t.Helper()
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	read := func(path string) []byte {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	assertBytes := func(label string, got, want []byte) {
		t.Helper()
		if !bytes.Equal(got, want) {
			t.Errorf("%s: got %q, want %q", label, got, want)
		}
	}

	git(root, "init", "--template=")
	git(root, "symbolic-ref", "HEAD", "refs/heads/source")
	git(root, "config", "user.name", "Worktree Test")
	git(root, "config", "user.email", "worktree@example.invalid")
	git(root, "config", "core.autocrlf", "true")
	const selected = "fixture.txt"
	const unrelated = "unselected.txt"
	selectedSource := filepath.Join(root, selected)
	unrelatedSource := filepath.Join(root, unrelated)
	pinnedBytes := []byte("pinned\nsecond line\n")
	write(selectedSource, pinnedBytes)
	write(unrelatedSource, []byte("unselected at base\n"))
	git(root, "add", "--", selected, unrelated)
	git(root, "commit", "-m", "pinned base")
	pinned := strings.TrimSpace(string(git(root, "rev-parse", "HEAD")))
	assertBytes("pinned raw blob", git(root, "cat-file", "blob", pinned+":"+selected), pinnedBytes)

	stagedBytes := []byte("staged local edit\n")
	workingBytes := []byte("different unstaged local edit\n")
	tipBytes := []byte("new branch tip\n")
	write(unrelatedSource, stagedBytes)
	git(root, "add", "--", unrelated)
	write(selectedSource, tipBytes)
	git(root, "commit", "--only", "-m", "advance source", "--", selected)
	write(unrelatedSource, workingBytes)
	assertBytes("staged fixture", git(root, "show", ":"+unrelated), stagedBytes)
	sourceRef := git(root, "symbolic-ref", "HEAD")
	sourceHead := git(root, "rev-parse", "HEAD")
	if strings.TrimSpace(string(sourceHead)) == pinned {
		t.Fatal("source branch did not advance")
	}
	indexPath := filepath.Join(root, ".git", "index")
	index := read(indexPath)
	digest := sha256.Sum256(pinnedBytes)
	selection := GitWorktreeFile{Path: selected, SHA256: hex.EncodeToString(digest[:])}

	prepare := func() string {
		t.Helper()
		checkout, err := PrepareGitWorktree(root, pinned, parent, &selection)
		if err != nil {
			t.Fatalf("PrepareGitWorktree: %v", err)
		}
		t.Cleanup(func() {
			git(root, "worktree", "remove", "--force", "--", checkout)
			if err := os.Remove(filepath.Dir(checkout)); err != nil {
				t.Error(err)
			}
		})
		if filepath.Dir(filepath.Dir(checkout)) != parent {
			t.Fatalf("checkout %q is not in a fresh child of %q", checkout, parent)
		}
		assertBytes("checkout HEAD", git(checkout, "rev-parse", "HEAD"), []byte(pinned+"\n"))
		if out, err := gitCommand(checkout, "symbolic-ref", "--quiet", "HEAD").CombinedOutput(); err == nil {
			t.Fatalf("checkout HEAD is attached: %s", out)
		} else if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 1 {
			t.Fatalf("checking detached HEAD: %v\n%s", err, out)
		}
		entries, err := os.ReadDir(checkout)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
		if !reflect.DeepEqual(names, []string{".git", selected}) {
			t.Errorf("checkout entries = %q, want only .git and %s", names, selected)
		}
		if _, err := os.Lstat(filepath.Join(checkout, unrelated)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("unselected fixture lookup: got %v, want not exist", err)
		}
		data := read(filepath.Join(checkout, selected))
		assertBytes("selected raw bytes", data, pinnedBytes)
		if got := sha256.Sum256(data); got != digest {
			t.Errorf("selected raw SHA-256 = %x, want %x", got, digest)
		}
		return checkout
	}

	first, second := prepare(), prepare()
	if filepath.Dir(first) == filepath.Dir(second) {
		t.Fatal("worktrees share an enclosing directory")
	}
	write(filepath.Join(first, selected), []byte("first worktree only\n"))
	assertBytes("second worktree after first is edited", read(filepath.Join(second, selected)), pinnedBytes)

	for _, tc := range []struct {
		name string
		file GitWorktreeFile
	}{
		{"malformed digest", GitWorktreeFile{Path: selected, SHA256: "invalid"}},
		{"wrong digest", GitWorktreeFile{Path: selected, SHA256: strings.Repeat("0", 64)}},
		{"invalid path", GitWorktreeFile{Path: "../" + selected, SHA256: selection.SHA256}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkout, err := PrepareGitWorktree(root, pinned, parent, &tc.file)
			if checkout != "" || err == nil {
				t.Errorf("PrepareGitWorktree = (%q, %v), want empty checkout and an error", checkout, err)
			}
		})
	}
	entries, err := os.ReadDir(parent)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Errorf("destination parent has %d entries, want only the two successful worktrees", len(entries))
	}
	assertBytes("source HEAD ref", git(root, "symbolic-ref", "HEAD"), sourceRef)
	assertBytes("source HEAD commit", git(root, "rev-parse", "HEAD"), sourceHead)
	assertBytes("source index bytes", read(indexPath), index)
	assertBytes("source selected working bytes", read(selectedSource), tipBytes)
	assertBytes("source unrelated working bytes", read(unrelatedSource), workingBytes)
}
