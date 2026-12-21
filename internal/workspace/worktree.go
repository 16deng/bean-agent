package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

const (
	maxWorktreeIncludeBytes = 64 << 10
	worktreeLockNameMax     = 64
)

var worktreeNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// DefaultWorktreeIncludePatterns is used when a repository has no
// .worktreeinclude file.
func DefaultWorktreeIncludePatterns() []string {
	return []string{".env", ".env.local"}
}

// WorktreeRoot returns ~/.bean/worktrees/<project-slug>, never inside the repo.
func WorktreeRoot(project string) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return "", errors.New("cannot determine user home directory for worktrees")
	}
	slug := sanitizeWorktreeSegment(project)
	if slug == "" {
		slug = "project"
	}
	return filepath.Join(home, ".bean", "worktrees", slug), nil
}

func sanitizeWorktreeSegment(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '.' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-.")
	if len(out) > worktreeLockNameMax {
		out = strings.TrimRight(out[:worktreeLockNameMax], "-.")
	}
	return out
}

// WorktreePath computes a safe worktree directory directly under parentDir.
func WorktreePath(parentDir, name string) (string, error) {
	if !worktreeNamePattern.MatchString(name) {
		return "", fmt.Errorf("invalid worktree name %q", name)
	}
	if strings.TrimSpace(parentDir) == "" {
		return "", errors.New("worktree parent directory is required")
	}
	absParent, err := filepath.Abs(parentDir)
	if err != nil {
		return "", err
	}
	wt := filepath.Join(absParent, name)
	if !pathWithinDir(wt, absParent) {
		return "", fmt.Errorf("worktree path %q escapes parent", wt)
	}
	return wt, nil
}

func pathWithinDir(path, dir string) bool {
	if path == "" || dir == "" {
		return false
	}
	rel, err := filepath.Rel(filepath.Clean(dir), filepath.Clean(path))
	if err != nil {
		return false
	}
	return rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

func pathInsideOrEqual(path, dir string) bool {
	cleanPath := filepath.Clean(path)
	cleanDir := filepath.Clean(dir)
	if cleanPath == cleanDir {
		return true
	}
	rel, err := filepath.Rel(cleanDir, cleanPath)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// canonicalPathForCheck resolves symlinks on the longest existing ancestor so
// containment checks are stable on macOS where /var -> /private/var.
func canonicalPathForCheck(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		return filepath.Clean(p)
	}
	abs = filepath.Clean(abs)
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved
	}
	var tail []string
	cur := abs
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return abs
		}
		tail = append([]string{filepath.Base(cur)}, tail...)
		cur = parent
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			return filepath.Join(append([]string{resolved}, tail...)...)
		}
	}
}

// ReadWorktreeIncludePatterns reads .worktreeinclude from the repo root; if the
// file is absent the defaults (.env, .env.local) apply.
func ReadWorktreeIncludePatterns(repoRoot string) ([]string, error) {
	path := filepath.Join(repoRoot, ".worktreeinclude")
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return DefaultWorktreeIncludePatterns(), nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxWorktreeIncludeBytes {
		return nil, errors.New("invalid .worktreeinclude file")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var patterns []string
	for _, raw := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "!") {
			continue
		}
		line = strings.TrimPrefix(line, "./")
		if filepath.IsAbs(line) || strings.Contains(line, "..") || strings.ContainsAny(line, "\x00") {
			continue
		}
		patterns = append(patterns, line)
	}
	return patterns, nil
}

// CopyWorktreeInclude copies only git-ignored local files matching
// .worktreeinclude (or defaults) from repoRoot into the worktree. Tracked
// files are never overwritten and secrets keep 0600 permissions.
func CopyWorktreeInclude(ctx context.Context, repoRoot, wtPath string) ([]string, error) {
	rootAbs, err := filepath.Abs(repoRoot)
	if err != nil {
		return nil, err
	}
	if resolved, err := filepath.EvalSymlinks(rootAbs); err == nil {
		rootAbs = resolved
	}
	wtAbs, err := filepath.Abs(wtPath)
	if err != nil {
		return nil, err
	}
	wtAbs = canonicalPathForCheck(wtAbs)
	if pathInsideOrEqual(wtAbs, canonicalPathForCheck(rootAbs)) {
		return nil, errors.New("worktree path must be outside the source repository")
	}
	patterns, err := ReadWorktreeIncludePatterns(rootAbs)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool)
	var copied []string
	for _, pattern := range patterns {
		matches, err := expandIncludePattern(rootAbs, pattern)
		if err != nil {
			continue
		}
		for _, full := range matches {
			rel, err := filepath.Rel(rootAbs, full)
			if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
				continue
			}
			rel = filepath.ToSlash(rel)
			if seen[rel] {
				continue
			}
			info, err := os.Lstat(full)
			if err != nil || !info.Mode().IsRegular() {
				continue
			}
			// Only copy files ignored by Git (untracked local secrets/config).
			if ignored, err := gitIgnored(ctx, rootAbs, rel); err != nil || !ignored {
				continue
			}
			target := filepath.Join(wtAbs, filepath.FromSlash(rel))
			if !pathWithinDir(target, wtAbs) {
				continue
			}
			if _, err := os.Lstat(target); err == nil {
				continue // never overwrite tracked/present files
			}
			data, err := os.ReadFile(full)
			if err != nil {
				continue
			}
			if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
				return copied, err
			}
			if err := os.WriteFile(target, data, 0600); err != nil {
				return copied, err
			}
			_ = os.Chmod(target, 0600)
			seen[rel] = true
			copied = append(copied, rel)
		}
	}
	return copied, nil
}

func expandIncludePattern(rootAbs, pattern string) ([]string, error) {
	clean := filepath.FromSlash(pattern)
	if !strings.ContainsAny(clean, "*?[") {
		full := filepath.Join(rootAbs, clean)
		if !pathWithinDir(full, rootAbs) {
			return nil, nil
		}
		if info, err := os.Lstat(full); err == nil && info.Mode().IsRegular() {
			return []string{full}, nil
		}
		return nil, nil
	}
	// filepath.Glob supports single-segment wildcards; "**" is expanded by
	// walking the repository while skipping .git and node_modules.
	if strings.Contains(pattern, "**") {
		var out []string
		_ = filepath.WalkDir(rootAbs, func(p string, d os.DirEntry, err error) error {
			if err != nil || d == nil {
				return nil
			}
			if d.IsDir() {
				if d.Name() == ".git" || d.Name() == "node_modules" {
					return filepath.SkipDir
				}
				return nil
			}
			rel, relErr := filepath.Rel(rootAbs, p)
			if relErr != nil {
				return nil
			}
			if matchDoublestar(filepath.ToSlash(pattern), filepath.ToSlash(rel)) {
				out = append(out, p)
			}
			return nil
		})
		return out, nil
	}
	matches, err := filepath.Glob(filepath.Join(rootAbs, clean))
	if err != nil {
		return nil, err
	}
	var within []string
	for _, m := range matches {
		if pathWithinDir(m, rootAbs) {
			within = append(within, m)
		}
	}
	return within, nil
}

func matchDoublestar(pattern, path string) bool {
	pParts := strings.Split(pattern, "/")
	vParts := strings.Split(path, "/")
	var match func(pi, vi int) bool
	match = func(pi, vi int) bool {
		if pi == len(pParts) {
			return vi == len(vParts)
		}
		if pParts[pi] == "**" {
			for k := vi; k <= len(vParts); k++ {
				if match(pi+1, k) {
					return true
				}
			}
			return false
		}
		if vi >= len(vParts) {
			return false
		}
		ok, err := filepath.Match(pParts[pi], vParts[vi])
		if err != nil || !ok {
			return false
		}
		return match(pi+1, vi+1)
	}
	return match(0, 0)
}

func gitIgnored(ctx context.Context, repoRoot, rel string) (bool, error) {
	err := gitCommand(ctx, repoRoot, "check-ignore", "-q", "--", rel).Run()
	if err == nil {
		return true, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
		return false, nil
	}
	return false, err
}

// CreateWorktree creates a detached worktree outside the repository and copies
// ignored local files according to .worktreeinclude.
func CreateWorktree(ctx context.Context, repoRoot, parentDir, name string) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	wtPath, err := WorktreePath(parentDir, name)
	if err != nil {
		return "", err
	}
	root, err := repository(ctx, repoRoot)
	if err != nil {
		return "", fmt.Errorf("worktree requires a Git repository: %w", err)
	}
	absWT, err := filepath.Abs(wtPath)
	if err != nil {
		return "", err
	}
	rootCanon := canonicalPathForCheck(root)
	if pathInsideOrEqual(canonicalPathForCheck(absWT), rootCanon) {
		return "", errors.New("worktree must be created outside the business repository")
	}
	if err := os.MkdirAll(filepath.Dir(absWT), 0700); err != nil {
		return "", err
	}
	if _, err := head(ctx, root); err != nil {
		return "", errors.New("worktree requires an existing Git commit")
	}
	if _, err := gitWithDetails(ctx, root, nil, "worktree", "add", "--detach", absWT, "HEAD"); err != nil {
		return "", fmt.Errorf("create worktree: %w", err)
	}
	if _, err := CopyWorktreeInclude(ctx, root, absWT); err != nil {
		_ = RemoveWorktree(ctx, root, absWT)
		return "", fmt.Errorf("copy .worktreeinclude: %w", err)
	}
	return absWT, nil
}

// WorktreeExitStatus checks whether a worktree has uncommitted changes or
// commits not reachable from baseCommit before it may be removed.
func WorktreeExitStatus(ctx context.Context, wtPath, baseCommit string) (dirty bool, unmerged bool, err error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(wtPath) == "" {
		return false, false, errors.New("worktree path is empty")
	}
	statusOut, err := gitWithDetails(ctx, wtPath, nil, "status", "--porcelain")
	if err != nil {
		return false, false, err
	}
	dirty = len(strings.TrimSpace(string(statusOut))) > 0
	if strings.TrimSpace(baseCommit) != "" {
		countOut, err := gitWithDetails(ctx, wtPath, nil, "rev-list", "--count", strings.TrimSpace(baseCommit)+"..HEAD")
		if err != nil {
			return dirty, false, err
		}
		n, err := strconv.Atoi(strings.TrimSpace(string(countOut)))
		if err != nil {
			return dirty, false, err
		}
		unmerged = n > 0
	}
	return dirty, unmerged, nil
}

// RemoveWorktree removes a linked worktree after its path safety is verified.
// It refuses to touch paths inside the business repository.
func RemoveWorktree(ctx context.Context, repoRoot, wtPath string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(wtPath) == "" {
		return nil
	}
	root, err := repository(ctx, repoRoot)
	if err != nil {
		return err
	}
	absWT, err := filepath.Abs(wtPath)
	if err != nil {
		return err
	}
	absWT = canonicalPathForCheck(absWT)
	root = canonicalPathForCheck(root)
	if pathInsideOrEqual(absWT, root) {
		return errors.New("refusing to remove worktree inside the business repository")
	}
	if absWT == string(filepath.Separator) || filepath.Dir(absWT) == absWT {
		return errors.New("refusing to remove filesystem root")
	}
	if _, err := gitWithDetails(ctx, root, nil, "worktree", "remove", "--force", absWT); err != nil {
		// If Git already forgot the worktree, only remove the directory when
		// it contains a .git worktree file pointing back to the repo.
		if info, statErr := os.Stat(filepath.Join(absWT, ".git")); statErr == nil && info.Mode().IsRegular() {
			_ = os.RemoveAll(absWT)
			_, _ = gitWithDetails(ctx, root, nil, "worktree", "prune")
			return nil
		}
		return err
	}
	return nil
}
