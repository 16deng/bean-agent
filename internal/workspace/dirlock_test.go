//go:build linux || darwin

package workspace

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestTryAndAcquireDirLockMutualExclusion(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	root := t.TempDir()

	first, ok, err := TryLockDir(root)
	if err != nil || !ok || first == nil {
		t.Fatalf("first TryLockDir: lock=%v ok=%v err=%v", first, ok, err)
	}
	path := first.Path()
	if !strings.HasPrefix(path, filepath.Join(home, ".bean", "locks")) || !strings.HasSuffix(path, ".lock") {
		t.Fatalf("unexpected lock path %q", path)
	}

	second, ok, err := TryLockDir(root)
	if err != nil || ok || second != nil {
		t.Fatalf("second TryLockDir should report busy: lock=%v ok=%v err=%v", second, ok, err)
	}
	if held, err := DirLockHeld(root); err != nil || !held {
		t.Fatalf("DirLockHeld=%v err=%v, want true", held, err)
	}

	// AcquireDir with a cancelled context must return promptly while locked.
	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancel()
	start := time.Now()
	if l, err := AcquireDir(ctx, root); !errors.Is(err, context.DeadlineExceeded) || l != nil {
		t.Fatalf("AcquireDir while locked = (%v, %v), want deadline exceeded", l, err)
	}
	if time.Since(start) < 60*time.Millisecond {
		t.Fatalf("AcquireDir returned too early: %v", time.Since(start))
	}

	// A waiting AcquireDir receives the lock once the holder releases it.
	var wg sync.WaitGroup
	got := make(chan *DirLock, 1)
	wg.Add(1)
	go func() {
		defer wg.Done()
		ctx2, cancel2 := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel2()
		l, err := AcquireDir(ctx2, root)
		if err != nil {
			t.Errorf("waiting AcquireDir: %v", err)
			return
		}
		got <- l
	}()
	time.Sleep(50 * time.Millisecond)
	first.Release()
	first.Release() // idempotent
	select {
	case l := <-got:
		if l == nil {
			t.Fatal("nil lock after release")
		}
		// Normalized symlink aliases resolve to the same lock.
		alias := filepath.Join(root, ".")
		if held, err := DirLockHeld(alias); err != nil || !held {
			t.Fatalf("alias should see held lock: held=%v err=%v", held, err)
		}
		l.Release()
	case <-time.After(2 * time.Second):
		t.Fatal("waiting AcquireDir did not acquire after release")
	}
	wg.Wait()
	if held, err := DirLockHeld(root); err != nil || held {
		t.Fatalf("lock leaked after release: held=%v err=%v", held, err)
	}
	// Different directories do not conflict.
	other, ok, err := TryLockDir(t.TempDir())
	if err != nil || !ok {
		t.Fatalf("other dir lock: ok=%v err=%v", ok, err)
	}
	other.Release()
}

func TestNormalizeDirAndLockPathDeterministic(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	realDir := t.TempDir()
	link := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(realDir, link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	a, err := DirLockPath(realDir)
	if err != nil {
		t.Fatal(err)
	}
	b, err := DirLockPath(link + string(os.PathSeparator))
	if err != nil {
		t.Fatal(err)
	}
	if a != b {
		t.Fatalf("symlink alias produced different lock path:\n%s\n%s", a, b)
	}
	if strings.Contains(a, "..") {
		t.Fatalf("lock path not clean: %q", a)
	}
}
