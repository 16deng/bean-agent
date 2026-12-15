package workspace

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/16deng/bean-agent/internal/project"
)

func gitCommand(ctx context.Context, dir string, args ...string) *exec.Cmd {
	args = append([]string{"-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false",
		"-c", "maintenance.auto=false", "-c", "gc.auto=0", "-c", "submodule.recurse=false",
		"-c", "core.quotePath=true", "-C", dir}, args...)
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Env = append(cleanEnvironment("GIT_"), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_NO_REPLACE_OBJECTS=1", "GIT_OPTIONAL_LOCKS=0", "GIT_NO_LAZY_FETCH=1", "GIT_TERMINAL_PROMPT=0")
	return cmd
}

func git(ctx context.Context, dir string, data []byte, args ...string) ([]byte, error) {
	cmd := gitCommand(ctx, dir, args...)
	if data != nil {
		cmd.Stdin = bytes.NewReader(data)
	}
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %w", args[0], err)
	}
	return out, nil
}

func gitWithDetails(ctx context.Context, dir string, data []byte, args ...string) ([]byte, error) {
	cmd := gitCommand(ctx, dir, args...)
	if data != nil {
		cmd.Stdin = bytes.NewReader(data)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		detail := strings.TrimSpace(stderr.String())
		if detail == "" {
			detail = strings.TrimSpace(stdout.String())
		}
		if detail != "" {
			detail = strings.ReplaceAll(detail, "\r\n", "\n")
			if len(detail) > 512 {
				detail = detail[:512] + "…"
			}
			return nil, fmt.Errorf("git %s: %s", args[0], detail)
		}
		return nil, fmt.Errorf("git %s: %w", args[0], err)
	}
	return stdout.Bytes(), nil
}

func validGitBranchName(ctx context.Context, dir, branch string) error {
	if branch == "" || strings.HasPrefix(branch, "-") || strings.ContainsAny(branch, " \t\r\n") {
		return fmt.Errorf("invalid Git branch name %q", branch)
	}
	for _, r := range branch {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("invalid Git branch name %q", branch)
		}
	}
	if _, err := git(ctx, dir, nil, "check-ref-format", "--branch", branch); err != nil {
		return fmt.Errorf("invalid Git branch name %q", branch)
	}
	return nil
}

func gitBranchExists(ctx context.Context, dir, branch string) (bool, error) {
	cmd := gitCommand(ctx, dir, "show-ref", "--verify", "--quiet", "refs/heads/"+branch)
	err := cmd.Run()
	if err == nil {
		return true, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
		return false, nil
	}
	return false, fmt.Errorf("check branch %q: %w", branch, err)
}

func gitCurrentBranch(ctx context.Context, dir string) string {
	if out, err := git(ctx, dir, nil, "symbolic-ref", "--short", "-q", "HEAD"); err == nil {
		if name := strings.TrimSpace(string(out)); name != "" {
			return name
		}
	}
	if out, err := git(ctx, dir, nil, "rev-parse", "--short", "HEAD"); err == nil {
		if sha := strings.TrimSpace(string(out)); sha != "" {
			return sha
		}
	}
	return "HEAD"
}

func gitCheckPatch(ctx context.Context, dir string, patch []byte) error {
	_, err := gitWithDetails(ctx, dir, patch, "apply", "--check", "--whitespace=nowarn", "-")
	return err
}

func gitApplyPatch(ctx context.Context, dir string, patch []byte) error {
	_, err := gitWithDetails(ctx, dir, patch, "apply", "--whitespace=nowarn", "-")
	return err
}

func gitCreateAndSwitchBranch(ctx context.Context, dir, branch string) error {
	_, err := gitWithDetails(ctx, dir, nil, "switch", "-c", branch)
	return err
}

func patchAffectedFiles(patch []byte) []string {
	seen := make(map[string]bool)
	var files []string
	for _, line := range strings.Split(strings.ReplaceAll(string(patch), "\r\n", "\n"), "\n") {
		if strings.HasPrefix(line, "diff --git ") {
			parts := strings.SplitN(strings.TrimPrefix(line, "diff --git "), " b/", 2)
			if len(parts) == 2 {
				path := strings.Trim(parts[1], "\"")
				if path != "" && !seen[path] {
					seen[path] = true
					files = append(files, path)
				}
			}
		}
	}
	return files
}

func cleanEnvironment(prefix string) []string {
	var result []string
	for _, variable := range os.Environ() {
		if !strings.HasPrefix(variable, prefix) {
			result = append(result, variable)
		}
	}
	return result
}

func repository(ctx context.Context, dir string) (string, error) {
	out, err := git(ctx, dir, nil, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(strings.TrimSuffix(string(out), "\n"))
}

func head(ctx context.Context, dir string) (string, error) {
	out, err := git(ctx, dir, nil, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return "", err
	}
	return strings.TrimSuffix(string(out), "\n"), nil
}

func committed(ctx context.Context, dir, base, file string) (string, error) {
	out, err := git(ctx, dir, nil, "ls-tree", "-z", base, "--", ":(literal)"+file)
	if err != nil {
		return "", err
	}
	mode, oid, err := treeRecord(out, file)
	if err != nil || (mode != "100644" && mode != "100755") {
		return "", fmt.Errorf("%s is not a regular file at %s", file, base)
	}
	cmd := gitCommand(ctx, dir, "cat-file", "blob", oid)
	limited := &limitedBuffer{Limit: maxFile}
	cmd.Stdout = limited
	if err = cmd.Run(); err != nil || limited.Truncated ||
		!utf8.Valid(limited.Bytes()) || bytes.IndexByte(limited.Bytes(), 0) >= 0 {
		return "", fmt.Errorf("%s exceeds the text input limits", file)
	}
	return limited.String(), nil
}

func treeRecord(data []byte, file string) (mode, oid string, err error) {
	if len(data) == 0 {
		return "", "", fs.ErrNotExist
	}
	left, name, ok := bytes.Cut(bytes.TrimSuffix(data, []byte{0}), []byte{'\t'})
	fields := bytes.Fields(left)
	if !ok || string(name) != file || len(fields) != 3 {
		return "", "", errors.New("invalid Git tree entry")
	}
	return string(fields[0]), string(fields[2]), nil
}

func catalogue(ctx context.Context, dir, base string) ([]string, error) {
	out, err := git(ctx, dir, nil, "ls-tree", "-r", "-z", "--name-only", base)
	if err != nil {
		return nil, err
	}
	files := make([]string, 0)
	for _, name := range bytes.Split(out, []byte{0}) {
		if validPath(string(name)) {
			files = append(files, string(name))
			if len(files) == 1000 {
				break
			}
		}
	}
	return files, nil
}

// workspaceTree follows the AW detached-worktree flow. Git administration stays
// with the trusted launcher. The adapter receives selected bytes through stdin.
type workspaceTree struct {
	repo string
	dir  string
	root *os.Root
}

func makeTree(ctx context.Context, repo, parent, base string) (*workspaceTree, error) {
	w, err := openTree(ctx, repo, parent, base)
	if err != nil {
		return nil, err
	}
	if err := w.materialize(ctx, base); err != nil {
		w.close()
		return nil, err
	}
	return w, nil
}

// openTree registers a detached worktree with just the frozen index. Workflow
// execution can apply the approved dependencies before materializing files.
func openTree(ctx context.Context, repo, parent, base string) (*workspaceTree, error) {
	scratch, err := os.MkdirTemp(parent, "attempt-")
	if err != nil {
		return nil, err
	}
	w := &workspaceTree{repo: repo, dir: filepath.Join(scratch, "checkout")}
	if err = changeWorktreeRegistration(ctx, repo, "add", "--detach", "--no-checkout", "--", w.dir, base); err != nil {
		_ = os.Remove(scratch)
		return nil, err
	}
	w.root, err = os.OpenRoot(w.dir)
	if err == nil {
		_, err = git(ctx, w.dir, nil, "read-tree", base)
	}
	if err != nil {
		w.close()
		return nil, err
	}
	return w, nil
}

func (w *workspaceTree) close() {
	if w.root != nil {
		_ = w.root.Close()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := changeWorktreeRegistration(ctx, w.repo, "remove", "--force", "--", w.dir); err == nil {
		_ = os.Remove(filepath.Dir(w.dir))
	}
}

func changeWorktreeRegistration(ctx context.Context, repo string, args ...string) error {
	gitDir, err := commonGitDir(ctx, repo)
	if err != nil {
		return err
	}
	return project.WithGitWorktreeRegistration(ctx, gitDir, func() error {
		_, err := git(ctx, repo, nil, append([]string{"worktree"}, args...)...)
		return err
	})
}

func (w *workspaceTree) materialize(ctx context.Context, base string) error {
	// Materialize exact objects without running checkout hooks or smudge filters.
	tree, err := git(ctx, w.repo, nil, "ls-tree", "-r", "-z", base)
	if err != nil {
		return err
	}
	cmd := gitCommand(ctx, w.repo, "cat-file", "--batch")
	input, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	stream, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err = cmd.Start(); err != nil {
		return err
	}
	err = w.unpack(bytes.Split(bytes.TrimSuffix(tree, []byte{0}), []byte{0}), input, bufio.NewReader(stream))
	_ = input.Close()
	if err != nil {
		_ = cmd.Process.Kill()
	}
	wait := cmd.Wait()
	if err != nil {
		return err
	}
	if wait != nil {
		return fmt.Errorf("read approved Git base: %w", wait)
	}
	return nil
}

func (w *workspaceTree) unpack(entries [][]byte, input io.Writer, output *bufio.Reader) error {
	var total int64
	for _, entry := range entries {
		if len(entry) == 0 {
			continue
		}
		_, filename, ok := bytes.Cut(entry, []byte{'\t'})
		name := string(filename)
		mode, oid, err := treeRecord(entry, name)
		if !ok || err != nil || !validPath(name) || (mode != "100644" && mode != "100755" && mode != "120000") {
			return fmt.Errorf("unsupported Git entry %q", name)
		}
		if _, err = fmt.Fprintln(input, oid); err != nil {
			return err
		}
		header, err := output.ReadString('\n')
		fields := strings.Fields(header)
		if err != nil || len(fields) != 3 || fields[0] != oid || fields[1] != "blob" {
			return errors.New("Git did not return the selected blob")
		}
		size, err := strconv.ParseInt(fields[2], 10, 64)
		if err != nil || size < 0 || size > 256<<20-total {
			return errors.New("committed project snapshot exceeds 256 MiB")
		}
		total += size
		if err = w.root.MkdirAll(filepath.Dir(name), 0700); err != nil {
			return err
		}
		data := &io.LimitedReader{R: output, N: size}
		if mode == "120000" {
			if size > 4096 {
				return errors.New("Git symlink target exceeds 4096 bytes")
			}
			target, readErr := io.ReadAll(data)
			if readErr != nil {
				return readErr
			}
			err = w.root.Symlink(string(target), name)
		} else {
			perm := fs.FileMode(0600)
			if mode == "100755" {
				perm = 0700
			}
			err = w.write(name, data, perm, os.O_EXCL)
		}
		if err != nil {
			return err
		}
		if delimiter, err := output.ReadByte(); data.N != 0 || err != nil || delimiter != '\n' {
			return errors.New("truncated Git blob")
		}
	}
	return nil
}

func (w *workspaceTree) write(name string, data io.Reader, mode fs.FileMode, flags int) error {
	file, err := w.root.OpenFile(name, os.O_WRONLY|os.O_CREATE|flags, mode)
	if err != nil {
		return err
	}
	_, err = io.Copy(file, data)
	return errors.Join(err, file.Close())
}

// editable checks every component because a Git symlink whose destination
// happens to be inside the worktree is still outside a literal write grant.
func (w *workspaceTree) editable(file string) (fs.FileInfo, error) {
	if !validPath(file) {
		return nil, errors.New("invalid edit path")
	}
	var name string
	parts := strings.Split(file, "/")
	for i, part := range parts {
		name = filepath.Join(name, part)
		info, err := w.root.Lstat(name)
		if err != nil {
			return nil, err
		}
		if i == len(parts)-1 && info.Mode().IsRegular() {
			return info, nil
		}
		if !info.IsDir() || i == len(parts)-1 {
			return nil, fmt.Errorf("%s is not a regular file path", file)
		}
	}
	return nil, fs.ErrNotExist
}

func (w *workspaceTree) readText(file string) ([]byte, error) {
	f, err := w.root.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxFile+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxFile || !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return nil, errors.New("file exceeds the text input limits")
	}
	return data, nil
}

func validateChanges(changes []Change, paths []string) error {
	if len(changes) == 0 || len(changes) > len(paths) {
		return errors.New("the candidate must change at least one approved file")
	}
	allowed := stringsSet(paths)
	total := 0
	for _, change := range changes {
		if !allowed[change.Path] {
			return fmt.Errorf("duplicate or out-of-scope change to %q", change.Path)
		}
		delete(allowed, change.Path)
		if change.RenameFrom != "" {
			if !allowed[change.RenameFrom] {
				return fmt.Errorf("duplicate or out-of-scope rename source %q", change.RenameFrom)
			}
			if change.Content != nil {
				return errors.New("rename cannot include content")
			}
			delete(allowed, change.RenameFrom)
			continue
		}
		if change.Content != nil {
			total += len(*change.Content)
			if len(*change.Content) > maxFile || strings.ContainsRune(*change.Content, 0) || total > maxMaterial {
				return errors.New("the candidate exceeds the text delivery limit")
			}
		}
	}
	return nil
}

func (w *workspaceTree) apply(ctx context.Context, changes []Change) error {
	for _, change := range changes {
		if change.RenameFrom != "" {
			if err := w.rename(ctx, change.RenameFrom, change.Path); err != nil {
				return err
			}
			continue
		}
		info, err := w.editable(change.Path)
		missing := errors.Is(err, fs.ErrNotExist)
		if err != nil && !missing {
			return err
		}
		if change.Content == nil {
			if missing {
				return fmt.Errorf("cannot delete missing file %s", change.Path)
			}
			if err = w.root.Remove(change.Path); err != nil {
				return err
			}
			if err = w.removeFromIndex(ctx, change.Path); err != nil {
				return err
			}
			continue
		}
		if err = w.root.MkdirAll(filepath.Dir(change.Path), 0700); err != nil {
			return err
		}
		if err = w.write(change.Path, strings.NewReader(*change.Content), 0600, os.O_TRUNC); err != nil {
			return err
		}
		if err = w.addToIndex(ctx, change.Path, []byte(*change.Content), info); err != nil {
			return err
		}
	}
	return nil
}

func (w *workspaceTree) rename(ctx context.Context, from, to string) error {
	info, err := w.editable(from)
	if err != nil {
		return fmt.Errorf("rename source %q: %w", from, err)
	}
	if _, err = w.editable(to); err == nil {
		return fmt.Errorf("rename destination %q already exists", to)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("rename destination %q: %w", to, err)
	}
	data, err := w.readText(from)
	if err != nil {
		return fmt.Errorf("rename source %q: %w", from, err)
	}
	if err = w.root.MkdirAll(filepath.Dir(to), 0700); err != nil {
		return err
	}
	// Link preserves the bytes and mode and fails if the destination exists.
	if err = w.root.Link(from, to); err != nil {
		return err
	}
	if err = w.root.Remove(from); err != nil {
		return errors.Join(err, w.root.Remove(to))
	}
	if err = w.removeFromIndex(ctx, from); err != nil {
		return err
	}
	return w.addToIndex(ctx, to, data, info)
}

func (w *workspaceTree) addToIndex(ctx context.Context, file string, data []byte, info fs.FileInfo) error {
	mode := "100644"
	if info != nil && info.Mode().Perm()&0100 != 0 {
		mode = "100755"
	}
	oid, err := git(ctx, w.dir, data, "hash-object", "-w", "--no-filters", "--stdin")
	if err != nil {
		return err
	}
	_, err = git(ctx, w.dir, nil, "update-index", "--add", "--cacheinfo", mode+","+strings.TrimSpace(string(oid))+","+file)
	return err
}

func (w *workspaceTree) removeFromIndex(ctx context.Context, file string) error {
	_, err := git(ctx, w.dir, nil, "update-index", "--force-remove", "--", file)
	return err
}

func (w *workspaceTree) patch(ctx context.Context, base string, files []string) ([]byte, error) {
	args := []string{"diff", "--cached", "--binary", "--no-ext-diff", "--no-textconv", "--no-renames", base, "--"}
	for _, file := range files {
		args = append(args, ":(literal)"+file)
	}
	patch, err := git(ctx, w.dir, nil, args...)
	if err == nil && len(patch) == 0 {
		err = errors.New("candidate is identical to its Git base")
	}
	return patch, err
}

type limitedBuffer struct {
	bytes.Buffer
	Limit     int
	Truncated bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	size := len(p)
	if remaining := b.Limit - b.Len(); size > remaining {
		p = p[:remaining]
		b.Truncated = true
	}
	_, _ = b.Buffer.Write(p)
	return size, nil
}
