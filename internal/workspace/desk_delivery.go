package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"golang.org/x/term"
)

const deskOpenIssueDelivery = -3

type deskIssueDelivery struct {
	issue        int
	returnNotice string
}

type deskConfirmation struct {
	issue          int
	digest         string
	command        string
	reviewRequired bool
	approvePlan    bool
	fromIssue      bool
}

func (a deskConfirmation) confirmationScreen(columns, height int, notice string) (string, rune) {
	const reviewActions = "a Review  n Cancel"
	width := max(1, columns-1)
	prompt := "Accept delivery"
	if a.approvePlan {
		prompt = "Approve plan"
	}
	heading := detailLines(fmt.Sprintf("%s #%d?", prompt, a.issue), width)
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

func confirmationViewportChanged(resize <-chan os.Signal, fd, columns, height int) bool {
	currentColumns, currentHeight, err := term.GetSize(fd)
	select {
	case <-resize:
		return true
	default:
		return err != nil || columns != currentColumns || height != currentHeight
	}
}

func stableConfirmationViewport(ctx context.Context, resize <-chan os.Signal, fd, columns, height int) bool {
	if confirmationViewportChanged(resize, fd, columns, height) {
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
		return ctx.Err() == nil && !confirmationViewportChanged(resize, fd, columns, height)
	}
}

func (s Store) openDeskDetail(item row) (string, *deskConfirmation) {
	if i := item.reviewPlan; i != nil {
		if i.Number < 1 || i.Digest != digest(i.Plan) {
			return "Plan changed. Reopen Inbox.", nil
		}
		return item.load(), &deskConfirmation{issue: i.Number, digest: i.Digest, approvePlan: true}
	}
	if i := item.acceptDelivery; i != nil {
		detail, confirmation, err := s.openDeskDelivery(i)
		if err != nil {
			return err.Error(), nil
		}
		return detail, confirmation
	}
	if item.load != nil {
		return item.load(), nil
	}
	return item.detail, nil
}

func (i Issue) deliveryAcceptancePending() bool {
	return i.Phase == "awaiting_acceptance" && !i.Accepted
}

func (s Store) openDeskDelivery(i *Issue) (string, *deskConfirmation, error) {
	if i.Final == "" {
		return "", nil, fmt.Errorf("No final delivery for #%d", i.Number)
	}
	detail, err := s.deliveryDetail(*i, "integration", 1, i.Final)
	if err != nil || !i.deliveryAcceptancePending() {
		return detail, nil, err
	}
	return detail, &deskConfirmation{issue: i.Number, digest: i.Final}, nil
}

func (s Store) openIssueDelivery(number int) (string, *deskConfirmation, error) {
	latest, err := s.read()
	if err != nil {
		return "", nil, err
	}
	issue, err := latest.issue(number)
	if err != nil {
		return "", nil, err
	}
	detail, confirmation, err := s.openDeskDelivery(issue)
	if confirmation != nil {
		confirmation.fromIssue = true
	}
	return detail, confirmation, err
}

func (s Store) recordDeskConfirmation(ctx context.Context, action deskConfirmation) (string, bool) {
	if action.approvePlan {
		err := s.recordPlanApproval(ctx, &action.issue, action.digest, action.command)
		switch {
		case err == nil || errors.Is(err, errDiscussionAlreadyReceived):
			return fmt.Sprintf("Approved plan #%d", action.issue), true
		case errors.Is(err, errApprovalRecorded):
			return fmt.Sprintf("Plan #%d already approved", action.issue), true
		case errors.Is(err, errApprovalDigest):
			return "Plan changed. Reopen Inbox.", true
		default:
			return err.Error(), false
		}
	}
	err := s.recordDeliveryAcceptance(action.issue, action.digest, action.command, true)
	switch {
	case err == nil || errors.Is(err, errDiscussionAlreadyReceived):
		return fmt.Sprintf("Accepted delivery #%d", action.issue), true
	case errors.Is(err, errAcceptanceRecorded):
		return fmt.Sprintf("Delivery #%d already accepted", action.issue), true
	case errors.Is(err, errAcceptanceDigest):
		if action.fromIssue {
			return "Delivery changed. Reopen delivery.", true
		}
		return "Delivery changed. Reopen Inbox.", true
	default:
		return err.Error(), false
	}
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
