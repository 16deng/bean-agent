//go:build linux || darwin

package workspace

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func initWorktreeRepo(t *testing.T) string {
	t.Helper()
	repo := t.TempDir()
	testGit(t, repo, "init", "-q")
	testGit(t, repo, "config", "user.name", "Test")
	testGit(t, repo, "config", "user.email", "test@example.invalid")
	if err := os.WriteFile(filepath.Join(repo, ".gitignore"), []byte(".env\n.env.local\nsecrets/\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "tracked.txt"), []byte("tracked\n"), 0600); err != nil {
		t.Fatal(err)
	}
	testGit(t, repo, "add", ".")
	testGit(t, repo, "commit", "-qm", "init")
	return repo
}

func TestWorktreeIncludeCopyExitGuardAndRemove(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	repo := initWorktreeRepo(t)
	if err := os.WriteFile(filepath.Join(repo, ".env"), []byte("SECRET=top\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".env.local"), []byte("LOCAL=1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repo, "secrets"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "secrets", "a.txt"), []byte("token-file\n"), 0600); err != nil {
		t.Fatal(err)
	}
	// .worktreeinclude overrides defaults: .env.local must no longer be copied.
	if err := os.WriteFile(filepath.Join(repo, ".worktreeinclude"), []byte("# local\n.env\nsecrets/*.txt\n"), 0600); err != nil {
		t.Fatal(err)
	}
	root, err := WorktreeRoot("bean-agent")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(root, filepath.Join(home, ".bean", "worktrees")) {
		t.Fatalf("WorktreeRoot = %q", root)
	}
	base := testGit(t, repo, "rev-parse", "HEAD")
	wt, err := CreateWorktree(context.Background(), repo, root, "wt-one")
	if err != nil {
		t.Fatalf("CreateWorktree: %v", err)
	}
	t.Cleanup(func() { _ = RemoveWorktree(context.Background(), repo, wt) })
	if !strings.HasPrefix(wt, filepath.Join(home, ".bean", "worktrees")) {
		t.Fatalf("worktree created outside managed root: %q", wt)
	}
	envData, err := os.ReadFile(filepath.Join(wt, ".env"))
	if err != nil || string(envData) != "SECRET=top\n" {
		t.Fatalf("ignored .env not copied: %q err=%v", envData, err)
	}
	if info, _ := os.Stat(filepath.Join(wt, ".env")); info == nil || info.Mode().Perm() != 0600 {
		t.Fatalf(".env copied mode = %v, want 0600", info)
	}
	if data, err := os.ReadFile(filepath.Join(wt, "secrets", "a.txt")); err != nil || string(data) != "token-file\n" {
		t.Fatalf("secrets/*.txt not copied: %q err=%v", data, err)
	}
	if _, err := os.Stat(filepath.Join(wt, ".env.local")); !os.IsNotExist(err) {
		t.Fatalf(".env.local should not be copied when .worktreeinclude overrides defaults, err=%v", err)
	}
	if data, _ := os.ReadFile(filepath.Join(wt, "tracked.txt")); string(data) != "tracked\n" {
		t.Fatalf("tracked file wrong in worktree: %q", data)
	}

	// Clean worktree: no dirty, no unmerged commits.
	dirty, unmerged, err := WorktreeExitStatus(context.Background(), wt, base)
	if err != nil || dirty || unmerged {
		t.Fatalf("fresh worktree status = dirty:%v unmerged:%v err=%v", dirty, unmerged, err)
	}
	// Uncommitted file -> dirty requires keep/force confirmation.
	if err := os.WriteFile(filepath.Join(wt, "scratch.txt"), []byte("dirty\n"), 0600); err != nil {
		t.Fatal(err)
	}
	dirty, unmerged, err = WorktreeExitStatus(context.Background(), wt, base)
	if err != nil || !dirty || unmerged {
		t.Fatalf("dirty worktree status = dirty:%v unmerged:%v err=%v", dirty, unmerged, err)
	}
	// Committing gives an unmerged commit relative to base.
	testGit(t, wt, "add", "scratch.txt")
	testGit(t, wt, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-qm", "work")
	dirty, unmerged, err = WorktreeExitStatus(context.Background(), wt, base)
	if err != nil || dirty || !unmerged {
		t.Fatalf("committed worktree status = dirty:%v unmerged:%v err=%v", dirty, unmerged, err)
	}

	// CreateWorktree must refuse any destination inside the source repo.
	if _, err := CreateWorktree(context.Background(), repo, filepath.Join(repo, "inside"), "wt"); err == nil {
		t.Fatal("CreateWorktree accepted a path inside the business repository")
	}
	if _, err := CreateWorktree(context.Background(), repo, root, "wt-two"); err != nil {
		// create second worktree for inside-repo removal refusal check below
		t.Fatalf("second worktree: %v", err)
	} else {
		// RemoveWorktree refuses paths inside the business repo.
		if err := RemoveWorktree(context.Background(), repo, repo); err == nil {
			t.Fatal("RemoveWorktree accepted the repository root")
		}
	}
	if err := RemoveWorktree(context.Background(), repo, wt); err != nil {
		t.Fatalf("RemoveWorktree: %v", err)
	}
	if _, err := os.Stat(wt); !os.IsNotExist(err) {
		t.Fatalf("worktree still exists after removal: %v", err)
	}
}

func TestWorktreeIncludeDefaultsWhenFileMissing(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	repo := initWorktreeRepo(t)
	_ = os.WriteFile(filepath.Join(repo, ".env"), []byte("A=1\n"), 0600)
	_ = os.WriteFile(filepath.Join(repo, ".env.local"), []byte("B=2\n"), 0600)
	root, err := WorktreeRoot("defaults")
	if err != nil {
		t.Fatal(err)
	}
	wt, err := CreateWorktree(context.Background(), repo, root, "wt-defaults")
	if err != nil {
		t.Fatalf("CreateWorktree: %v", err)
	}
	t.Cleanup(func() { _ = RemoveWorktree(context.Background(), repo, wt) })
	for _, name := range []string{".env", ".env.local"} {
		if _, err := os.Stat(filepath.Join(wt, name)); err != nil {
			t.Fatalf("default include %s not copied: %v", name, err)
		}
	}
}

func TestRunGCProtectsInPlaceAndCleansManagedOnly(t *testing.T) {
	now := time.Date(2026, 12, 20, 1, 0, 0, 0, time.UTC)
	old := now.Add(-30 * 24 * time.Hour)

	logsDir := t.TempDir()
	cacheDir := t.TempDir()
	writeAged := func(dir, name string, data string, mod time.Time) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, mod, mod); err != nil {
			t.Fatal(err)
		}
		return p
	}
	oldLog := writeAged(logsDir, "old.log", "old", old)
	newLog := writeAged(logsDir, "new.log", "new", now.Add(-time.Hour))
	// Cache quota 100 bytes: three 60-byte files with increasing mtimes.
	cacheOld := writeAged(cacheDir, "c1", strings.Repeat("a", 60), old.Add(48*time.Hour))
	cacheMid := writeAged(cacheDir, "c2", strings.Repeat("b", 60), now.Add(-2*time.Hour))
	cacheNew := writeAged(cacheDir, "c3", strings.Repeat("c", 60), now.Add(-time.Hour))

	// In-place task workdir represents a real business repo; never delete it.
	inPlaceDir := filepath.Join(t.TempDir(), "repo")
	if err := os.MkdirAll(filepath.Join(inPlaceDir, "node_modules", "pkg"), 0700); err != nil {
		t.Fatal(err)
	}
	keepFile := filepath.Join(inPlaceDir, "node_modules", "pkg", "index.js")
	if err := os.WriteFile(keepFile, []byte("module.exports = 1\n"), 0600); err != nil {
		t.Fatal(err)
	}

	wtRoot := t.TempDir()
	orphanWT := filepath.Join(wtRoot, "orphan-wt")
	activeWT := filepath.Join(wtRoot, "active-wt")
	outsideWT := filepath.Join(t.TempDir(), "outside-wt")
	for _, d := range []string{orphanWT, activeWT, outsideWT} {
		if err := os.MkdirAll(d, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "f"), []byte("x"), 0600); err != nil {
			t.Fatal(err)
		}
	}

	res, err := RunGC(context.Background(), GCOptions{
		LogsDir: logsDir, CacheDir: cacheDir, WorktreeRoot: wtRoot,
		Now: now, MaxAge: GCDefaultMaxAge, QuotaBytes: 100,
		Records: []GCRecord{
			{ID: "inplace-orphan", Mode: GCModeInPlace, WorkDir: inPlaceDir, UpdatedAt: old, Active: false, Orphan: true},
			{ID: "orphan-wt", Mode: GCModeWorktree, WorkDir: inPlaceDir, Worktree: orphanWT, UpdatedAt: old, Orphan: true},
			{ID: "active-wt", Mode: GCModeWorktree, WorkDir: filepath.Join(t.TempDir(), "wd"), Worktree: activeWT, UpdatedAt: old, Active: true},
			{ID: "outside-wt", Mode: GCModeWorktree, Worktree: outsideWT, UpdatedAt: old, Orphan: true},
			{ID: "unknown-mode", Mode: "", WorkDir: inPlaceDir, UpdatedAt: old, Orphan: true},
		},
	})
	if err != nil {
		t.Fatalf("RunGC: %v", err)
	}
	if _, err := os.Stat(oldLog); !os.IsNotExist(err) {
		t.Fatalf("expired log not removed: %v", err)
	}
	if _, err := os.Stat(newLog); err != nil {
		t.Fatalf("fresh log removed: %v", err)
	}
	if _, err := os.Stat(cacheOld); !os.IsNotExist(err) {
		t.Fatalf("oldest cache file should be evicted: %v", err)
	}
	// After expired cleanup c1 is gone already (old); quota evicts c2 to reach 60 <= 100.
	if _, err := os.Stat(cacheMid); !os.IsNotExist(err) {
		t.Fatalf("quota eviction should remove c2: %v", err)
	}
	if _, err := os.Stat(cacheNew); err != nil {
		t.Fatalf("newest cache file must remain: %v", err)
	}
	if _, err := os.Stat(keepFile); err != nil {
		t.Fatalf("in_place task directory was touched by GC: %v", err)
	}
	if _, err := os.Stat(filepath.Join(inPlaceDir, "node_modules")); err != nil {
		t.Fatalf("in_place node_modules was removed: %v", err)
	}
	if _, err := os.Stat(orphanWT); !os.IsNotExist(err) {
		t.Fatalf("orphan worktree not removed: %v", err)
	}
	if _, err := os.Stat(activeWT); err != nil {
		t.Fatalf("active worktree removed: %v", err)
	}
	if _, err := os.Stat(outsideWT); err != nil {
		t.Fatalf("worktree outside managed root was removed: %v", err)
	}
	foundProtected := false
	for _, id := range res.ProtectedInPlace {
		if id == "inplace-orphan" {
			foundProtected = true
		}
	}
	if !foundProtected {
		t.Fatalf("in_place record not reported protected: %+v", res)
	}
	if len(res.WorktreesRemoved) != 1 || res.WorktreesRemoved[0] != orphanWT {
		t.Fatalf("worktrees removed = %v, want [%s]", res.WorktreesRemoved, orphanWT)
	}
	if len(res.Skipped) < 2 {
		t.Fatalf("expected skipped records for outside/unknown modes: %+v", res)
	}
}

func TestRunGCQuotaSceneWithInPlaceProtected(t *testing.T) {
	now := time.Date(2026, 12, 20, 1, 0, 0, 0, time.UTC)
	cacheDir := t.TempDir()
	for i, name := range []string{"a", "b", "c"} {
		p := filepath.Join(cacheDir, name)
		_ = os.WriteFile(p, []byte(strings.Repeat("x", 80)), 0600)
		mod := now.Add(time.Duration(i-3) * time.Hour)
		_ = os.Chtimes(p, mod, mod)
	}
	workDir := t.TempDir()
	workFile := filepath.Join(workDir, "source.go")
	_ = os.WriteFile(workFile, []byte("package main\n"), 0600)
	res, err := RunGC(context.Background(), GCOptions{
		CacheDir: cacheDir, Now: now, QuotaBytes: 160,
		Records: []GCRecord{{ID: "inplace", Mode: GCModeInPlace, WorkDir: workDir, Active: true}},
	})
	if err != nil {
		t.Fatalf("RunGC: %v", err)
	}
	if len(res.CacheRemoved) != 1 {
		t.Fatalf("quota should evict exactly one oldest cache file: %v", res.CacheRemoved)
	}
	if _, err := os.Stat(workFile); err != nil {
		t.Fatalf("in_place workdir touched during quota GC: %v", err)
	}
	if len(res.ProtectedInPlace) != 1 || res.ProtectedInPlace[0] != "inplace" {
		t.Fatalf("protected = %v", res.ProtectedInPlace)
	}
}

func TestWorktreeContainmentThroughSymlinkedAncestor(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	realBase := t.TempDir()
	repo := filepath.Join(realBase, "repo")
	if err := os.MkdirAll(repo, 0700); err != nil {
		t.Fatal(err)
	}
	testGit(t, repo, "init", "-q")
	testGit(t, repo, "config", "user.name", "Test")
	testGit(t, repo, "config", "user.email", "test@example.invalid")
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("x\n"), 0600); err != nil {
		t.Fatal(err)
	}
	testGit(t, repo, "add", ".")
	testGit(t, repo, "commit", "-qm", "init")
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(realBase, alias); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	repoViaAlias := filepath.Join(alias, "repo")
	if _, err := CreateWorktree(context.Background(), repoViaAlias, filepath.Join(realBase, "repo", "inside"), "w"); err == nil {
		t.Fatal("symlinked path inside repository was accepted as worktree parent")
	}
	wt, err := CreateWorktree(context.Background(), repoViaAlias, filepath.Join(realBase, "wtroot"), "w")
	if err != nil {
		t.Fatalf("CreateWorktree via alias: %v", err)
	}
	if err := RemoveWorktree(context.Background(), repoViaAlias, wt); err != nil {
		t.Fatalf("RemoveWorktree via alias: %v", err)
	}
}
