package workspace

import (
	"bytes"
	"context"
	"encoding/json"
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

type deskApplyAction struct {
	issue      int
	digest     string
	branch     string
	files      []string
	confirming bool
}

type ApplyResult struct {
	Issue     int      `json:"issue"`
	Digest    string   `json:"digest"`
	Branch    string   `json:"branch"`
	Created   bool     `json:"created"`
	Files     []string `json:"files"`
	FileCount int      `json:"file_count"`
}

func (a deskApplyAction) confirmationScreen(columns, height int, notice string) (string, rune) {
	width := max(1, columns-1)
	target := "current worktree"
	if a.branch != "" {
		target = "new branch " + a.branch
	}
	fileSummary := strings.Join(a.files, ", ")
	if len(a.files) > 5 {
		fileSummary = fmt.Sprintf("%s, ... (+%d more)", strings.Join(a.files[:5], ", "), len(a.files)-5)
	}
	lines := detailLines(fmt.Sprintf("Apply accepted delivery #%d to %s?", a.issue, target), width)
	lines = append(lines, detailLines("SHA-256: "+a.digest, width)...)
	lines = append(lines, detailLines(fmt.Sprintf("Files (%d): %s", len(a.files), fileSummary), width)...)
	actions := detailLines("y Confirm apply  n Cancel", width)
	spare := height - len(lines) - len(actions)
	if columns < 2 || spare < 0 {
		return "Resize to confirm\nn Cancel", 0
	}
	if notice != "" {
		feedback := detailLines(notice, width)
		lines = append(lines, feedback[:min(spare, len(feedback))]...)
	}
	return strings.Join(append(lines, actions...), "\n"), 'y'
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

func (s Store) openDeskDetail(item row) (deskDetail, *deskConfirmation) {
	if i := item.reviewPlan; i != nil {
		if i.Number < 1 || i.Digest != digest(i.Plan) {
			return deskDetail{text: "Plan changed. Reopen Inbox."}, nil
		}
		return item.load(), &deskConfirmation{issue: i.Number, digest: i.Digest, approvePlan: true}
	}
	if i := item.acceptDelivery; i != nil {
		detail, err := s.deliveryDetail(*i, "integration", 1, i.Final)
		if err != nil {
			return deskDetail{text: err.Error()}, nil
		}
		return detail, &deskConfirmation{issue: i.Number, digest: i.Final}
	}
	if item.load != nil {
		return item.load(), nil
	}
	return deskDetail{text: item.detail}, nil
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

func (s Store) deliveryDetail(i Issue, task string, attempt int, sha string) (deskDetail, error) {
	c, err := s.candidate(&i, task, attempt, sha)
	if err != nil {
		return deskDetail{}, err
	}
	reports, _ := json.MarshalIndent(c.Tests, "", "  ")
	detail := sha + "\n"
	if task == "integration" && i.Summary != "" {
		detail += "\n" + i.Summary + "\n"
	}
	return deskDetail{text: detail + "\n" + string(reports) + "\n", patch: string(c.Patch)}, nil
}

func (s Store) verifyAcceptedDelivery(ctx context.Context, issueNumber int, expectedDigest string) (State, *Issue, Candidate, error) {
	state, err := s.read()
	if err != nil {
		return State{}, nil, Candidate{}, err
	}
	if err := state.verifyExecutionProject(ctx); err != nil {
		return State{}, nil, Candidate{}, err
	}
	i, err := state.issue(issueNumber)
	if err != nil {
		return State{}, nil, Candidate{}, err
	}
	if !i.Accepted || i.Final == "" {
		return State{}, nil, Candidate{}, fmt.Errorf("delivery #%d is not accepted yet; accept it before applying", issueNumber)
	}
	if expectedDigest != "" && i.Final != expectedDigest {
		return State{}, nil, Candidate{}, fmt.Errorf("delivery #%d digest changed; reopen Inbox", issueNumber)
	}
	c, err := s.candidate(i, "integration", 1, i.Final)
	if err != nil {
		return State{}, nil, Candidate{}, err
	}
	if len(bytes.TrimSpace(c.Patch)) == 0 {
		return State{}, nil, Candidate{}, fmt.Errorf("accepted delivery #%d has an empty patch", issueNumber)
	}
	return state, i, c, nil
}

func (s Store) CheckAcceptedPatch(ctx context.Context, issueNumber int, expectedDigest, branch string) (ApplyResult, error) {
	state, i, c, err := s.verifyAcceptedDelivery(ctx, issueNumber, expectedDigest)
	if err != nil {
		return ApplyResult{}, err
	}
	if branch != "" {
		if err := validGitBranchName(ctx, state.Repository, branch); err != nil {
			return ApplyResult{}, err
		}
		exists, err := gitBranchExists(ctx, state.Repository, branch)
		if err != nil {
			return ApplyResult{}, err
		}
		if exists {
			return ApplyResult{}, fmt.Errorf("branch %q already exists; refusing to overwrite", branch)
		}
	}
	if err := gitCheckPatch(ctx, state.Repository, c.Patch); err != nil {
		return ApplyResult{}, fmt.Errorf("patch check failed (%v); worktree unchanged — use \"bean workspace patch %d\" to apply manually", err, issueNumber)
	}
	files := patchAffectedFiles(c.Patch)
	targetBranch := branch
	if targetBranch == "" {
		targetBranch = gitCurrentBranch(ctx, state.Repository)
	}
	return ApplyResult{
		Issue:     i.Number,
		Digest:    i.Final,
		Branch:    targetBranch,
		Created:   branch != "",
		Files:     files,
		FileCount: len(files),
	}, nil
}

func (s Store) ApplyAcceptedPatch(ctx context.Context, issueNumber int, expectedDigest, branch string) (ApplyResult, error) {
	state, i, c, err := s.verifyAcceptedDelivery(ctx, issueNumber, expectedDigest)
	if err != nil {
		return ApplyResult{}, err
	}
	if branch != "" {
		if err := validGitBranchName(ctx, state.Repository, branch); err != nil {
			return ApplyResult{}, err
		}
		exists, err := gitBranchExists(ctx, state.Repository, branch)
		if err != nil {
			return ApplyResult{}, err
		}
		if exists {
			return ApplyResult{}, fmt.Errorf("branch %q already exists; refusing to overwrite", branch)
		}
	}
	if err := gitCheckPatch(ctx, state.Repository, c.Patch); err != nil {
		return ApplyResult{}, fmt.Errorf("patch check failed (%v); worktree unchanged — use \"bean workspace patch %d\" to apply manually", err, issueNumber)
	}
	if branch != "" {
		if err := gitCreateAndSwitchBranch(ctx, state.Repository, branch); err != nil {
			return ApplyResult{}, err
		}
	}
	if err := gitApplyPatch(ctx, state.Repository, c.Patch); err != nil {
		return ApplyResult{}, fmt.Errorf("patch apply failed (%v); use \"bean workspace patch %d\" to apply manually", err, issueNumber)
	}
	files := patchAffectedFiles(c.Patch)
	targetBranch := branch
	if targetBranch == "" {
		targetBranch = gitCurrentBranch(ctx, state.Repository)
	}
	return ApplyResult{
		Issue:     i.Number,
		Digest:    i.Final,
		Branch:    targetBranch,
		Created:   branch != "",
		Files:     files,
		FileCount: len(files),
	}, nil
}
