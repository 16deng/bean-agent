//go:build linux || darwin

package workspace

import (
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestDiscussionComposerRecoversAlreadyAppliedCommand(t *testing.T) {
	s := Store{Dir: t.TempDir()}
	state := State{Version: 1, Issues: []Issue{{Number: 1}}}
	if err := atomicJSON(s.Dir, s.statePath(), state); err != nil {
		t.Fatal(err)
	}
	c, err := s.openDiscussionComposer(0)
	if err != nil {
		t.Fatal(err)
	}
	// Leave the draft at the on-disk point an interrupted client would leave.
	comment := "checked exact candidate"
	entry := "/comment 1 - " + comment
	draft := discussionDraft{Text: entry, Cursor: len(entry), MessageID: rand.Text()}
	c.draft = draft
	if err := c.checkpoint(); err != nil {
		c.unlock()
		t.Fatal(err)
	}
	err = s.submitDiscussionText(t.Context(), entry, draft.MessageID)
	c.unlock()
	if err != nil {
		t.Fatal(err)
	}
	reopened, err := s.openDiscussionComposer(0)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.unlock()
	if reopened.draft != (discussionDraft{}) {
		t.Fatalf("an applied command was restored as an unsent draft: %+v", reopened.draft)
	}
	if err := s.submitDiscussionText(t.Context(), entry, draft.MessageID); !errors.Is(err, errDiscussionAlreadyReceived) {
		t.Fatalf("replaying the same command should return the saved state: %v", err)
	}
	got, err := s.read()
	if err != nil {
		t.Fatal(err)
	}
	comments := got.Issues[0].Comments
	if len(comments) != 1 || comments[0].Text != comment || len(got.DiscussionCommands) != 1 {
		t.Fatalf("expected exactly one applied comment and its receipt: %+v", got)
	}
}

func TestIssueComposerRecoversRecordedMessage(t *testing.T) {
	s := Store{Dir: t.TempDir()}
	initial := State{Version: 1, Issues: []Issue{{Number: 1}, {Number: 2}}}
	if err := atomicJSON(s.Dir, s.statePath(), initial); err != nil {
		t.Fatal(err)
	}
	const body = "/approve is part of this issue message"
	var pending discussionDraft
	func() {
		c, err := s.openDiscussionComposer(1)
		if err != nil {
			t.Fatal(err)
		}
		defer c.unlock()
		c.draft = discussionDraft{Text: body, Cursor: len(body)}

		// Let the draft checkpoint succeed while the ledger write fails.
		blocked := filepath.Join(s.Dir, "state.lock")
		if err := os.Mkdir(blocked, 0700); err != nil {
			t.Fatal(err)
		}
		if sent, err := s.sendDiscussionDraft(t.Context(), c); sent || err == nil {
			t.Fatalf("failed ledger write reported as sent: sent=%v err=%v", sent, err)
		}
		if err := readJSON(c.path, &pending); err != nil {
			t.Fatal(err)
		}
		if pending != c.draft || pending.Text != body || pending.MessageID == "" {
			t.Fatalf("failed write did not retain the exact draft: %+v", pending)
		}
		state, err := s.read()
		if err != nil || len(state.Issues[0].Comments) != 0 || state.receivedDiscussion(pending.MessageID) {
			t.Fatalf("failed write left a ledger change: %+v err=%v", state, err)
		}
		if err := os.Remove(blocked); err != nil {
			t.Fatal(err)
		}
		if sent, err := s.sendDiscussionDraft(t.Context(), c); !sent || err != nil {
			t.Fatalf("retry did not record the issue message: sent=%v err=%v", sent, err)
		}
		// Disconnect after the durable write and before the draft is cleared on disk.
	}()

	reopened, err := s.openDiscussionComposer(1)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.unlock()
	if reopened.draft != (discussionDraft{}) {
		t.Fatalf("an already recorded message reopened as unsent: %+v", reopened.draft)
	}
	reopened.draft = pending
	if sent, err := s.sendDiscussionDraft(t.Context(), reopened); !sent || err != nil {
		t.Fatalf("replay did not recognize the saved receipt: sent=%v err=%v", sent, err)
	}
	got, err := s.read()
	if err != nil {
		t.Fatal(err)
	}
	comments := got.Issues[0].Comments
	if len(comments) != 1 || comments[0].Text != body || comments[0].Ticket != "" ||
		len(got.Issues[1].Comments) != 0 || len(got.Discussion) != 0 ||
		len(got.DiscussionCommands) != 1 || got.DiscussionCommands[0] != pending.MessageID {
		t.Fatalf("expected one message in issue #1 and its original receipt: %+v", got)
	}
}
