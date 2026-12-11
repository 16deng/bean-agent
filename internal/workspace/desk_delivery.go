package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"golang.org/x/term"
)

type deskConfirmation struct {
	issue          int
	digest         string
	command        string
	reviewRequired bool
	approvePlan    bool
}

type deskDeliveryLink struct {
	issue     Issue
	task      string
	attempt   int
	digest    string
	canAccept bool
}

type deskDeliveryView struct {
	number    int
	testLog   string
	showTests bool
	changesAt detailAnchor
	testsAt   detailAnchor
}

func (v *deskDeliveryView) anchor() *detailAnchor {
	if v.showTests {
		return &v.testsAt
	}
	return &v.changesAt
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

func (s Store) openDeskDetail(item row) (string, *deskConfirmation, *deskDeliveryView) {
	if i := item.reviewPlan; i != nil {
		if i.Number < 1 || i.Digest != digest(i.Plan) {
			return "Plan changed. Reopen Inbox.", nil, nil
		}
		return item.load(), &deskConfirmation{issue: i.Number, digest: i.Digest, approvePlan: true}, nil
	}
	if link := item.delivery; link != nil {
		c, err := s.candidate(&link.issue, link.task, link.attempt, link.digest)
		if err != nil {
			return err.Error(), nil, nil
		}
		var action *deskConfirmation
		if link.canAccept {
			action = &deskConfirmation{issue: link.issue.Number, digest: link.digest}
		}
		summary, report := deliveryTestReport(link.digest, c.Tests)
		detail := link.digest + "\n\n" + summary + "\n"
		if link.task == "integration" && link.issue.Summary != "" {
			detail += "\n" + link.issue.Summary + "\n"
		}
		return detail + "\n" + string(c.Patch), action,
			&deskDeliveryView{number: link.issue.Number, testLog: report}
	}
	if item.load != nil {
		return item.load(), nil, nil
	}
	return item.detail, nil, nil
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
		return "Delivery changed. Reopen Inbox.", true
	default:
		return err.Error(), false
	}
}

func deliveryTestReport(digest string, tests []TestResult) (summary, report string) {
	if len(tests) == 0 {
		const absent = "No test results recorded"
		return absent, digest + "\n\n" + absent
	}
	var log strings.Builder
	failed := 0
	for _, test := range tests {
		status := "PASS"
		if test.Exit != 0 {
			status = "FAIL"
			failed++
		}
		fmt.Fprintf(&log, "\n\n%s  %s  (exit %d)\n", status, test.Name, test.Exit)
		if test.Output == "" {
			log.WriteString("No output recorded")
		} else {
			log.WriteString(strings.TrimRight(test.Output, "\r\n"))
		}
	}
	summary = fmt.Sprintf("Checks  %d passed · %d failed", len(tests)-failed, failed)
	return summary, digest + "\n" + summary + log.String()
}
