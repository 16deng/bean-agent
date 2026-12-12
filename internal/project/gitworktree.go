//go:build linux || darwin

package project

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// GitWorktreeFile selects one regular file from the pinned commit. SHA256 is
// the lowercase hexadecimal SHA-256 of the raw blob bytes, without Git filters.
type GitWorktreeFile struct {
	Path   string
	SHA256 string
}

// PrepareGitWorktree creates a detached, no-checkout worktree in a fresh private
// directory under parent. A nil selection leaves only Git's administrative
// pointer in the checkout. On success the caller owns worktree removal and
// removal of its enclosing temporary directory.
//
// The source repository, its configuration and object storage, and the local
// Git installation must be trusted. Callers must not concurrently rename or
// replace the source or destination directories. The linked worktree shares
// Git objects and administration; this is not an access isolation boundary.
func PrepareGitWorktree(root, commit, parent string, selection *GitWorktreeFile) (checkout string, err error) {
	return prepareGitWorktree(root, commit, parent, selection, nil)
}

// expected, when non-nil, also binds the raw blob byte for byte before add.
func prepareGitWorktree(root, commit, parent string, selection *GitWorktreeFile, expected []byte) (checkout string, err error) {
	if (!gitWTLowerHex(commit, 40) && !gitWTLowerHex(commit, 64)) || !filepath.IsAbs(root) || !filepath.IsAbs(parent) {
		return "", errors.New("expected absolute directories and a full lowercase commit OID")
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return "", err
	}
	parent, err = filepath.EvalSymlinks(parent)
	if err != nil {
		return "", err
	}
	if err = gitWTPrivateParent(parent); err != nil {
		return "", err
	}
	git := func(args ...string) ([]byte, error) { return gitWTRun(root, "", nil, args...) }
	top, err := git("rev-parse", "--show-toplevel")
	if err != nil {
		return "", err
	}
	if string(top) != root+"\n" {
		return "", errors.New("source must be the worktree root")
	}
	var commonDir string
	for _, flag := range []string{"--git-common-dir", "--absolute-git-dir"} {
		out, e := git("rev-parse", "--path-format=absolute", flag)
		if e != nil {
			return "", e
		}
		admin, e := filepath.EvalSymlinks(strings.TrimSuffix(string(out), "\n"))
		if e != nil {
			return "", e
		}
		if !gitWTOutside(admin, parent) {
			return "", errors.New("destination parent is inside Git administration")
		}
		if flag == "--git-common-dir" {
			commonDir = admin
		}
	}
	if !gitWTOutside(root, parent) {
		return "", errors.New("destination parent is inside the source worktree")
	}
	actual, err := git("rev-parse", "--verify", "--end-of-options", commit+"^{commit}")
	if err != nil {
		return "", err
	}
	if string(actual) != commit+"\n" {
		return "", errors.New("OID does not identify the exact commit")
	}

	var path string
	var content []byte
	if selection != nil {
		path = selection.Path
		if !gitWTPath(path) || !gitWTLowerHex(selection.SHA256, 64) {
			return "", errors.New("invalid selected path or SHA-256")
		}
		entry, e := git("--literal-pathspecs", "ls-tree", "--full-tree", "-z", commit, "--", path)
		if e != nil {
			return "", e
		}
		header, name, ok := bytes.Cut(entry, []byte{'\t'})
		fields := strings.Split(string(header), " ")
		if !ok || string(name) != path+"\x00" || len(fields) != 3 ||
			(fields[0] != "100644" && fields[0] != "100755") || fields[1] != "blob" ||
			!gitWTLowerHex(fields[2], len(commit)) {
			return "", errors.New("selection is not an exact regular file in the commit")
		}
		limit := int64(16 << 20)
		if expected != nil {
			limit = int64(len(expected))
		}
		sizeOut, e := git("cat-file", "-s", fields[2])
		if e != nil {
			return "", e
		}
		size, e := strconv.ParseInt(strings.TrimSuffix(string(sizeOut), "\n"), 10, 64)
		if e != nil || size < 0 || size > limit || (expected != nil && size != limit) {
			return "", errors.New("selected blob size mismatch or limit exceeded")
		}
		content, err = git("cat-file", "blob", fields[2])
		if err != nil {
			return "", err
		}
		digest := sha256.Sum256(content)
		if int64(len(content)) != size || hex.EncodeToString(digest[:]) != selection.SHA256 || (expected != nil && !bytes.Equal(content, expected)) {
			return "", errors.New("selected blob SHA-256 mismatch")
		}
	}

	dir, err := os.MkdirTemp(parent, "mig-git-01-")
	if err != nil {
		return "", err
	}
	target := filepath.Join(dir, "checkout")
	attempted, added := false, false
	defer func() {
		if err == nil {
			return
		}
		if attempted {
			// An interrupted add can leave a registration. Remove only this
			// exact worktree, never run a repository-wide prune. If Git cannot
			// confirm removal, retain the private directory for the operator.
			if e := removeGitWorktree(root, commonDir, target); e != nil {
				if added || !errors.Is(err, os.ErrExist) {
					err = errors.Join(err, fmt.Errorf("retained %s: %w", dir, e))
				}
				return
			}
		}
		if e := os.Remove(dir); e != nil {
			err = errors.Join(err, fmt.Errorf("could not remove private directory %s: %w", dir, e))
		}
	}()
	if _, e := os.Lstat(target); !errors.Is(e, os.ErrNotExist) {
		if e == nil {
			e = os.ErrExist
		}
		return "", e
	}
	if err = WithGitWorktreeRegistration(context.Background(), commonDir, func() error {
		attempted = true
		_, err := git("worktree", "add", "--detach", "--no-checkout", "--", target, commit)
		return err
	}); err != nil {
		return "", err
	}
	added = true
	if path != "" {
		if err = gitWTPublish(target, path, content); err != nil {
			return "", err
		}
	}
	return target, nil
}

func removeGitWorktree(root, commonDir, checkout string) error {
	return WithGitWorktreeRegistration(context.Background(), commonDir, func() error {
		_, err := gitWTRun(root, "", nil, "worktree", "remove", "--force", "--", checkout)
		return err
	})
}

// Use system Git with no inherited Git environment. For standalone apply,
// ceiling is the checkout itself and dir is its sole selected subdirectory.
func gitWTRun(dir, ceiling string, input []byte, args ...string) ([]byte, error) {
	return gitWTRunContext(context.Background(), dir, ceiling, input, args...)
}

func gitWTRunContext(ctx context.Context, dir, ceiling string, input []byte, args ...string) ([]byte, error) {
	cmd, err := gitWTCommandContext(ctx, dir, ceiling, args...)
	if err != nil {
		return nil, err
	}
	cmd.Stdin = bytes.NewReader(input)
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %w", args[0], err)
	}
	return out, nil
}

func gitWTCommandContext(ctx context.Context, dir, ceiling string, args ...string) (*exec.Cmd, error) {
	flags := []string{"--no-replace-objects",
		"-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false",
		"-c", "core.untrackedCache=false", "-c", "gc.auto=0",
		"-c", "maintenance.auto=false", "-c", "submodule.recurse=false",
		"-c", "protocol.allow=never", "-c", "core.attributesFile=/dev/null",
		"-c", "apply.ignoreWhitespace=no"}
	gitArgs := append(flags, args...)
	cmd := exec.CommandContext(ctx, "/usr/bin/git", gitArgs...)
	env := []string{"PATH=/usr/bin:/bin", "LC_ALL=C", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0", "GIT_ATTR_NOSYSTEM=1", "GIT_NO_LAZY_FETCH=1", "GIT_ALLOW_PROTOCOL="}
	if ceiling != "" {
		// Git interprets colons as separators, not as literal path bytes.
		if strings.Contains(ceiling, ":") {
			return nil, errors.New("checkout path cannot be used as a Git discovery ceiling")
		}
		// Git apply may recreate a file. Keep the new inode private without
		// changing the parent process's umask or interpolating arguments.
		cmd = exec.CommandContext(ctx, "/bin/sh", append([]string{"-c", "umask 077 && exec /usr/bin/git \"$@\"", "git"}, gitArgs...)...)
		env = append(env, "GIT_CEILING_DIRECTORIES="+ceiling)
	}
	cmd.Dir = dir
	cmd.Env = env
	return cmd, nil
}

func gitWTLowerHex(s string, n int) bool {
	if len(s) != n {
		return false
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func gitWTOutside(root, dir string) bool {
	rel, err := filepath.Rel(root, dir)
	return err == nil && (rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

func gitWTPrivateParent(path string) error {
	uid := uint32(os.Geteuid())
	for dir := path; ; dir = filepath.Dir(dir) {
		var st unix.Stat_t
		if err := unix.Lstat(dir, &st); err != nil {
			return err
		}
		if filepath.Dir(dir) == dir && st.Mode&unix.S_IFMT == unix.S_IFDIR && st.Mode&0022 == 0 {
			return nil
		}
		if st.Mode&unix.S_IFMT != unix.S_IFDIR || (st.Uid != uid && st.Uid != 0) ||
			(dir == path && (st.Uid != uid || st.Mode&0022 != 0)) ||
			(st.Mode&0022 != 0 && st.Mode&unix.S_ISVTX == 0) {
			return fmt.Errorf("untrusted destination directory: %s", dir)
		}
		if filepath.Dir(dir) == dir {
			return nil
		}
	}
}

func gitWTPath(path string) bool {
	for _, part := range strings.Split(path, "/") {
		if part == "" || part == "." || part == ".." || strings.EqualFold(part, ".git") {
			return false
		}
		for _, c := range part {
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '-') {
				return false
			}
		}
	}
	return true
}

// Reuse Bean's descriptor-relative, no-follow parent walk. Unlike Host.Publish,
// this operation must reject even a byte-identical preexisting entry, and it
// also supports a selected file directly at the checkout root.
func gitWTPublish(root, path string, content []byte) error {
	h, err := Open(root)
	if err != nil {
		return err
	}
	defer h.Close()
	dir, name := h.root, path
	if strings.Contains(path, "/") {
		dir, name, err = h.parent(path, true)
		if err != nil {
			return err
		}
		defer dir.Close()
	}
	// Stage outside the checkout to avoid colliding with the selected name.
	stage, err := os.CreateTemp(filepath.Dir(root), ".blob-")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(stage.Name()) }()
	_, err = stage.Write(content)
	if err == nil {
		err = stage.Sync()
	}
	if e := stage.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	if err = unix.Linkat(unix.AT_FDCWD, stage.Name(), int(dir.Fd()), name, 0); err != nil {
		return err
	}
	if err = os.Remove(stage.Name()); err != nil {
		return err
	}
	return dir.Sync()
}
