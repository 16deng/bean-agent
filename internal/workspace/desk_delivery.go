package workspace

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"golang.org/x/term"
)

type deliveryAcceptance struct {
	issue          int
	digest         string
	command        string
	reviewRequired bool
}

func (a deliveryAcceptance) confirmationScreen(columns, height int, notice string) (string, rune) {
	const reviewActions = "a Review  n Cancel"
	width := max(1, columns-1)
	heading := detailLines(fmt.Sprintf("Accept delivery #%d?", a.issue), width)
	lines := append(heading, detailLines(a.digest, width)...)
	actions, action := detailLines("y Confirm  n Cancel", width), 'y'
	if a.reviewRequired {
		actions, action = detailLines(reviewActions, width), 'a'
	}
	spare := height - len(lines) - len(actions)
	if columns < 2 || spare < 0 {
		return "Resize to confirm\nn Cancel", 0
	}
	if notice != "" {
		feedback := detailLines(notice, width)
		if len(feedback) > spare {
			// Give the failure room and require another review of the digest.
			actions, action = detailLines(reviewActions, width), 'a'
			lines, spare = heading, height-len(heading)-len(actions)
		}
		lines = append(lines, feedback[:min(spare, len(feedback))]...)
	}
	return strings.Join(append(lines, actions...), "\n"), action
}

func deliveryViewportChanged(resize <-chan os.Signal, fd, columns, height int) bool {
	currentColumns, currentHeight, err := term.GetSize(fd)
	select {
	case <-resize:
		return true
	default:
		return err != nil || columns != currentColumns || height != currentHeight
	}
}

func stableDeliveryViewport(ctx context.Context, resize <-chan os.Signal, fd, columns, height int) bool {
	if deliveryViewportChanged(resize, fd, columns, height) {
		return false
	}
	// TTY input can become ready before the asynchronous SIGWINCH notification.
	settle := time.NewTimer(50 * time.Millisecond)
	defer settle.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-resize:
		return false
	case <-settle.C:
		return ctx.Err() == nil && !deliveryViewportChanged(resize, fd, columns, height)
	}
}

func (s Store) openDeskDetail(item row) (string, *deliveryAcceptance) {
	if i := item.acceptDelivery; i != nil {
		detail, err := s.deliveryDetail(*i, "integration", 1, i.Final)
		if err != nil {
			return err.Error(), nil
		}
		return detail, &deliveryAcceptance{issue: i.Number, digest: i.Final}
	}
	if item.load != nil {
		return item.load(), nil
	}
	return item.detail, nil
}

func (s Store) deliveryDetail(i Issue, task string, attempt int, sha string) (string, error) {
	c, err := s.candidate(&i, task, attempt, sha)
	if err != nil {
		return "", err
	}
	reports, _ := json.MarshalIndent(c.Tests, "", "  ")
	detail := sha + "\n"
	if task == "integration" && i.Summary != "" {
		detail += "\n" + i.Summary + "\n"
	}
	return detail + "\n" + string(reports) + "\n\n" + string(c.Patch), nil
}
