//go:build linux || darwin

package workspace

import (
	"crypto/rand"
	"errors"
	"testing"
)

func TestDiscussionComposerRecoversAlreadyAppliedCommand(t *testing.T) {
	s := Store{Dir: t.TempDir()}
	state := State{Version: 1, Issues: []Issue{{Number: 1}}}
	if err := atomicJSON(s.Dir, s.statePath(), state); err != nil {
		t.Fatal(err)
	}
	c, err := s.openDiscussionComposer()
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
	reopened, err := s.openDiscussionComposer()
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
