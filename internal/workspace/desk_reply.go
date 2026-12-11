package workspace

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/16deng/bean-agent/internal/adapter/codex"
)

const maxReplyPreview = 4096

type discussionSendResult struct {
	sent bool
	err  error
}

type discussionSend struct {
	received chan struct{}
	finished chan discussionSendResult

	mu     sync.Mutex
	itemID string
	text   string
	tool   string
	done   bool
}

func (s Store) startDiscussionDraft(ctx context.Context, composer *discussionComposer) (*discussionSend, error) {
	d := &composer.draft
	if strings.TrimSpace(d.Text) == "" {
		return nil, errors.New("Enter a message")
	}
	if d.MessageID == "" {
		d.MessageID = rand.Text()
	}
	if err := composer.checkpoint(); err != nil {
		return nil, err
	}
	send := &discussionSend{received: make(chan struct{}), finished: make(chan discussionSendResult, 1)}
	message := *d
	go func() {
		err := s.submitDiscussionTextWithUpdates(ctx, message.Text, message.MessageID, send)
		if err == nil {
			send.finished <- discussionSendResult{sent: true}
			return
		}
		select {
		case <-send.received:
		default:
			state, readErr := s.read()
			if readErr != nil || !state.receivedDiscussion(message.MessageID) {
				send.finished <- discussionSendResult{err: errors.Join(err, readErr)}
				return
			}
		}
		if errors.Is(err, errDiscussionAlreadyReceived) {
			err = nil
		} else {
			err = fmt.Errorf("Message saved; follow-up failed: %w", err)
		}
		send.finished <- discussionSendResult{sent: true, err: err}
	}()
	return send, nil
}

func (s *discussionSend) update(update codex.TurnUpdate) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if update.TurnDone {
		s.text, s.tool, s.done = "", "", true
		return
	}
	if update.Tool != "" {
		s.tool = update.Tool + " " + update.Status
		return
	}
	if len(update.ItemID) > 128 {
		return
	}
	if s.itemID != update.ItemID {
		s.itemID, s.text = update.ItemID, ""
	}
	delta := update.Delta
	if len(delta) >= maxReplyPreview {
		s.text = ""
		delta = delta[len(delta)-maxReplyPreview:]
	}
	text := s.text + delta
	drop := max(0, len(text)-maxReplyPreview)
	for drop < len(text) && !utf8.RuneStart(text[drop]) {
		drop++
	}
	s.text = strings.Clone(text[drop:])
}

func (s *discussionSend) replyLines(columns int, saving bool) []string {
	s.mu.Lock()
	tool, text, done := s.tool, s.text, s.done
	s.mu.Unlock()
	if done {
		return nil
	}
	status := "waiting for reply"
	switch {
	case saving:
		status = "saving message"
	case tool != "":
		status = tool
	case text != "":
		status = "replying"
	}
	lines := detailLines(strings.TrimRight(text, "\n"), max(12, columns)-1)
	return []string{"Main Agent · " + status, lines[len(lines)-1]}
}
