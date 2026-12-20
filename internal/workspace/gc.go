package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	// GCDefaultMaxAge is the default expiry for managed logs/cache entries.
	GCDefaultMaxAge = 7 * 24 * time.Hour
	// GCModeInPlace marks a task that edits the business directory directly.
	GCModeInPlace = "in_place"
	// GCModeWorktree marks a task isolated in a managed worktree.
	GCModeWorktree = "worktree"
)

// GCRecord is one task record considered by non-destructive garbage collection.
type GCRecord struct {
	ID        string    `json:"id"`
	Mode      string    `json:"mode"` // "in_place" | "worktree"
	WorkDir   string    `json:"work_dir"`
	Worktree  string    `json:"worktree,omitempty"`
	UpdatedAt time.Time `json:"updated_at"`
	Active    bool      `json:"active"`
	Orphan    bool      `json:"orphan"`
}

// GCOptions configures one GC sweep. It only removes expired files under
// LogsDir/CacheDir plus orphaned worktrees under WorktreeRoot. In-place task
// directories are never touched regardless of age, orphan state or quota.
type GCOptions struct {
	Records        []GCRecord
	LogsDir        string
	CacheDir       string
	WorktreeRoot   string
	Now            time.Time
	MaxAge         time.Duration
	QuotaBytes     int64
	RemoveWorktree func(path string) error // optional test hook
}

// GCResult reports what one GC sweep removed or protected.
type GCResult struct {
	LogsRemoved      []string `json:"logs_removed,omitempty"`
	CacheRemoved     []string `json:"cache_removed,omitempty"`
	WorktreesRemoved []string `json:"worktrees_removed,omitempty"`
	ProtectedInPlace []string `json:"protected_in_place,omitempty"`
	Skipped          []string `json:"skipped,omitempty"`
}

// RunGC performs the non-destructive managed cleanup:
//   - in_place records are always protected: their WorkDir is never removed,
//     even when orphaned, inactive, expired or over quota;
//   - only expired regular files under LogsDir/CacheDir are deleted; cache
//     additionally enforces QuotaBytes by evicting oldest files first;
//   - only orphaned/aged inactive worktree records whose Worktree path is
//     contained in WorktreeRoot may be removed through the worktree removal hook.
func RunGC(ctx context.Context, opts GCOptions) (GCResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	now := opts.Now
	if now.IsZero() {
		now = time.Now()
	}
	maxAge := opts.MaxAge
	if maxAge <= 0 {
		maxAge = GCDefaultMaxAge
	}
	var res GCResult
	var errs []string

	if strings.TrimSpace(opts.LogsDir) != "" {
		removed, err := cleanManagedDir(ctx, opts.LogsDir, now, maxAge, 0)
		res.LogsRemoved = append(res.LogsRemoved, removed...)
		if err != nil {
			errs = append(errs, fmt.Sprintf("logs: %v", err))
		}
	}
	if strings.TrimSpace(opts.CacheDir) != "" {
		removed, err := cleanManagedDir(ctx, opts.CacheDir, now, maxAge, opts.QuotaBytes)
		res.CacheRemoved = append(res.CacheRemoved, removed...)
		if err != nil {
			errs = append(errs, fmt.Sprintf("cache: %v", err))
		}
	}

	rootAbs := ""
	if strings.TrimSpace(opts.WorktreeRoot) != "" {
		if abs, err := filepath.Abs(opts.WorktreeRoot); err == nil {
			if resolved, rerr := filepath.EvalSymlinks(abs); rerr == nil {
				abs = resolved
			}
			rootAbs = filepath.Clean(abs)
		}
	}
	for _, rec := range opts.Records {
		select {
		case <-ctx.Done():
			return res, ctx.Err()
		default:
		}
		mode := strings.ToLower(strings.TrimSpace(rec.Mode))
		if mode == GCModeInPlace {
			// Red line: never delete an in_place work directory or any path
			// inside it under any circumstance.
			res.ProtectedInPlace = append(res.ProtectedInPlace, rec.ID)
			continue
		}
		if mode != GCModeWorktree {
			res.Skipped = append(res.Skipped, rec.ID+":unknown_mode")
			continue
		}
		if strings.TrimSpace(rec.Worktree) == "" {
			res.Skipped = append(res.Skipped, rec.ID+":no_worktree")
			continue
		}
		aged := !rec.UpdatedAt.IsZero() && now.Sub(rec.UpdatedAt) > maxAge
		if !rec.Orphan && !(!rec.Active && aged) {
			continue
		}
		wtAbs, err := filepath.Abs(rec.Worktree)
		if err != nil {
			res.Skipped = append(res.Skipped, rec.ID+":invalid_path")
			continue
		}
		if resolved, err := filepath.EvalSymlinks(wtAbs); err == nil {
			wtAbs = resolved
		}
		wtAbs = filepath.Clean(wtAbs)
		if rootAbs == "" || !pathWithinDir(wtAbs, rootAbs) {
			res.Skipped = append(res.Skipped, rec.ID+":outside_worktree_root")
			continue
		}
		if rec.WorkDir != "" && pathInsideOrEqual(rootAbs, rec.WorkDir) {
			res.Skipped = append(res.Skipped, rec.ID+":worktree_root_inside_workdir")
			continue
		}
		remove := opts.RemoveWorktree
		if remove == nil {
			remove = func(path string) error {
				if path == "" || path == string(filepath.Separator) || filepath.Dir(path) == path {
					return errors.New("refusing to remove filesystem root")
				}
				return os.RemoveAll(path)
			}
		}
		if err := remove(wtAbs); err != nil {
			errs = append(errs, fmt.Sprintf("remove worktree %s: %v", rec.ID, err))
			continue
		}
		res.WorktreesRemoved = append(res.WorktreesRemoved, wtAbs)
	}
	if len(errs) > 0 {
		return res, errors.New(strings.Join(errs, "; "))
	}
	return res, nil
}

type managedFile struct {
	path string
	mod  time.Time
	size int64
}

func cleanManagedDir(ctx context.Context, dir string, now time.Time, maxAge time.Duration, quota int64) ([]string, error) {
	info, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%s is not a directory", dir)
	}
	var files []managedFile
	var removed []string
	// Clean expired files and collect remaining regular files for quota.
	walkErr := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			return nil
		}
		if now.Sub(fi.ModTime()) > maxAge {
			if os.Remove(p) == nil {
				removed = append(removed, p)
				return nil
			}
		}
		files = append(files, managedFile{path: p, mod: fi.ModTime(), size: fi.Size()})
		return nil
	})
	if walkErr != nil {
		return removed, walkErr
	}
	if quota > 0 {
		var total int64
		for _, f := range files {
			total += f.size
		}
		if total > quota {
			sort.Slice(files, func(i, j int) bool {
				if !files[i].mod.Equal(files[j].mod) {
					return files[i].mod.Before(files[j].mod)
				}
				return files[i].path < files[j].path
			})
			for total > quota && len(files) > 0 {
				f := files[0]
				files = files[1:]
				if os.Remove(f.path) == nil {
					removed = append(removed, f.path)
					total -= f.size
				}
			}
		}
	}
	return removed, nil
}
