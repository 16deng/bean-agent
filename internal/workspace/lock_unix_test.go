//go:build linux || darwin

package workspace

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"golang.org/x/sys/unix"
)

func TestDiscussionDraftLeaseReopensWithSharedDescriptor(t *testing.T) {
	s := Store{Dir: t.TempDir()}
	owner, err := s.openDiscussionComposer(0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(owner.unlock)

	// A duplicate shares the lock's open file description, as a forked child
	// does until exec closes the inherited descriptor.
	retained := duplicateLockDescriptor(t, filepath.Join(s.Dir, "discussion-draft.lock"))
	defer unix.Close(retained)
	assertBusy := func() {
		t.Helper()
		competing, err := s.openDiscussionComposer(0)
		if err == nil {
			competing.unlock()
			t.Fatal("a second composer acquired the active draft lease")
		}
		if err.Error() != "open discussion draft: workspace operation is already running" {
			t.Fatalf("expected the active draft lease error: %v", err)
		}
	}
	assertBusy()

	draft := discussionDraft{Text: "draft", Cursor: len("draft")}
	owner.draft = draft
	if err := owner.close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := s.openDiscussionComposer(0)
	if err != nil {
		t.Fatalf("could not reopen the draft after the owner released its lease: %v", err)
	}
	defer reopened.unlock()
	if reopened.draft != draft {
		t.Fatalf("reopened draft: got %+v, want %+v", reopened.draft, draft)
	}
	owner.unlock()
	assertBusy()
}

func duplicateLockDescriptor(t *testing.T, path string) int {
	t.Helper()
	var lockInfo unix.Stat_t
	if err := unix.Stat(path, &lockInfo); err != nil {
		t.Fatal(err)
	}
	openDescriptors, err := os.Open("/dev/fd")
	if err != nil {
		t.Fatal(err)
	}
	defer openDescriptors.Close()
	// Read names without statting entries for descriptors that may have closed.
	names, err := openDescriptors.Readdirnames(-1)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		fd, err := strconv.Atoi(name)
		if err != nil {
			continue
		}
		var info unix.Stat_t
		if err := unix.Fstat(fd, &info); err != nil || info.Dev != lockInfo.Dev || info.Ino != lockInfo.Ino {
			continue
		}
		duplicate, err := unix.FcntlInt(uintptr(fd), unix.F_DUPFD_CLOEXEC, 0)
		if err != nil {
			t.Fatal(err)
		}
		return duplicate
	}
	t.Fatal("could not locate the draft lock descriptor")
	return -1
}
