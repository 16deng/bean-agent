package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/16deng/bean-agent/internal/adapter/codex"
)

type issueTurn struct {
	Thread string `json:"thread"`
	Turn   string `json:"turn"`
}

type issueMessage struct {
	ID      string    `json:"id"`
	Status  string    `json:"status"`
	Reason  string    `json:"reason,omitempty"`
	Attempt int       `json:"attempt,omitempty"`
	Target  issueTurn `json:"target,omitzero"`
	Reply   string    `json:"reply,omitempty"`
}

const (
	issueSaved      = "saved"
	issueQueued     = "queued"
	issueSending    = "sending"
	issueCheck      = "needs_check"
	issueReceived   = "received"
	issueReplyCheck = "reply_needs_check"
	issueRejected   = "rejected"
)

type issueMessageText struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

func (s Store) recordIssueMessage(ctx context.Context, number int, body, id string) error {
	if number < 1 || id == "" || strings.TrimSpace(body) == "" || len(body) > maxDiscussionBytes {
		return errors.New("an issue message requires a selected issue, message ID and text of at most 8192 bytes")
	}
	return s.updateDiscussionCommand(id, func(state *State) error {
		issue, err := state.issue(number)
		if err != nil {
			return err
		}
		message := &issueMessage{ID: id, Status: issueSaved, Reason: "No unique active Codex task"}
		comment := Comment{Text: body, At: time.Now().UTC(), Delivery: message}
		current, _ := state.current()
		if issue == current && issue.Approved && issue.Phase == "working" {
			ticket, run := singleRunningTask(issue)
			if run.IssueTurn != nil && len(run.Attempts) != 0 {
				attempt := run.Attempts[len(run.Attempts)-1].Number
				switch {
				case state.ProjectID == "" || state.verifyExecutionProject(ctx) != nil:
					message.Reason = "Project binding unavailable"
				case findIssueMessage(issue, ticket, attempt, *run.IssueTurn) != nil:
					message.Reason = "This turn already has an issue message"
				default:
					comment.Ticket = ticket
					message.Target, message.Attempt = *run.IssueTurn, attempt
					message.Status, message.Reason = issueQueued, ""
				}
			}
		}
		issue.Comments = append(issue.Comments, comment)
		return nil
	})
}

func singleRunningTask(issue *Issue) (string, Run) {
	var ticket string
	var run Run
	for _, task := range issue.Plan.Tickets {
		if candidate := issue.Runs[task.ID]; candidate.Status == "running" {
			if ticket != "" {
				return "", Run{}
			}
			ticket, run = task.ID, candidate
		}
	}
	return ticket, run
}

func issueMessageMatches(note *Comment, ticket string, attempt int, turn issueTurn) bool {
	return note.Delivery != nil && note.Ticket == ticket && note.Delivery.Attempt == attempt && note.Delivery.Target == turn
}

func findIssueMessage(issue *Issue, ticket string, attempt int, turn issueTurn) *Comment {
	for n := range issue.Comments {
		note := &issue.Comments[n]
		if issueMessageMatches(note, ticket, attempt, turn) {
			return note
		}
	}
	return nil
}

// The runner owns the only live connection. Other workbench frontends can save
// an input in the ledger, but cannot send or re-run a turn from a saved ID.
type issueInbox struct {
	store Store
	job   job
	turn  issueTurn
}

func (box *issueInbox) running(state *State) (*Issue, Run) {
	issue, _ := state.current()
	if issue == nil || issue.Number != box.job.issue.Number || issue.Digest != box.job.issue.Digest ||
		!issue.Approved || issue.Phase != "working" {
		return nil, Run{}
	}
	run := issue.Runs[box.job.ticket.ID]
	if run.Status != "running" || len(run.Attempts) == 0 || run.Attempts[len(run.Attempts)-1].Number != box.job.attempt {
		return nil, Run{}
	}
	return issue, run
}

func (box *issueInbox) OpenTurn(ctx context.Context, threadID, turnID string) error {
	turn := issueTurn{Thread: threadID, Turn: turnID}
	err := box.store.update(func(state *State) error {
		issue, run := box.running(state)
		if issue == nil || run.IssueTurn != nil || state.ProjectID == "" {
			return errors.New("Codex turn is outside the running task")
		}
		if err := state.verifyExecutionProject(ctx); err != nil {
			return err
		}
		run.IssueTurn = &turn
		issue.Runs[box.job.ticket.ID] = run
		return nil
	})
	if err == nil {
		box.turn = turn
	}
	return err
}

func (box *issueInbox) note(state *State) (*Issue, *Comment) {
	issue, run := box.running(state)
	if issue == nil || run.IssueTurn == nil || *run.IssueTurn != box.turn {
		return nil, nil
	}
	return issue, findIssueMessage(issue, box.job.ticket.ID, box.job.attempt, box.turn)
}

func (box *issueInbox) TakeInput(ctx context.Context) codex.TurnInput {
	state, err := box.store.read()
	if err != nil {
		return codex.TurnInput{}
	}
	_, note := box.note(&state)
	if note == nil || note.Delivery.Status != issueQueued {
		return codex.TurnInput{}
	}
	var payload []byte
	id := note.Delivery.ID
	err = box.store.update(func(state *State) error {
		issue, note := box.note(state)
		if note == nil || note.Delivery.ID != id || note.Delivery.Status != issueQueued {
			return errIdle
		}
		if ticket, _ := singleRunningTask(issue); ticket != box.job.ticket.ID {
			note.Delivery.Status, note.Delivery.Reason = issueRejected, "Issue no longer has one running task"
			return nil
		}
		if state.ProjectID == "" || state.verifyExecutionProject(ctx) != nil {
			note.Delivery.Status, note.Delivery.Reason = issueRejected, "Project binding unavailable"
			return nil
		}
		var err error
		payload, err = json.Marshal(struct {
			Message issueMessageText `json:"bean_issue_message"`
		}{Message: issueMessageText{ID: id, Text: note.Text}})
		if err != nil {
			return err
		}
		// The runner cannot claim another task until this bounded submission
		// finishes. Recovery will treat this marker as a possible send.
		note.Delivery.Status = issueSending
		return nil
	})
	if err != nil || len(payload) == 0 {
		return codex.TurnInput{}
	}
	return codex.TurnInput{Text: string(payload), Finish: func(result codex.InputDelivery) error {
		return box.recordDelivery(id, result)
	}}
}

func (box *issueInbox) recordDelivery(id string, result codex.InputDelivery) error {
	err := box.store.update(func(state *State) error {
		_, note := box.note(state)
		if note == nil || note.Delivery.ID != id || note.Delivery.Status != issueSending {
			return errIdle
		}
		switch result {
		case codex.InputReceived:
			note.Delivery.Status = issueReceived
		case codex.InputRejected:
			note.Delivery.Status, note.Delivery.Reason = issueRejected, "Codex rejected the input"
		default:
			note.Delivery.Status = issueCheck
		}
		return nil
	})
	if errors.Is(err, errIdle) {
		return nil
	}
	return err
}

func (box *issueInbox) finish(reply *issueMessageText) error {
	if box.turn == (issueTurn{}) {
		return nil
	}
	err := box.store.update(func(state *State) error {
		issue, run := box.running(state)
		if issue == nil || run.IssueTurn == nil || *run.IssueTurn != box.turn {
			return errIdle
		}
		if reply != nil && strings.TrimSpace(reply.Text) != "" && len(reply.Text) <= maxDiscussionBytes {
			if note := findIssueMessage(issue, box.job.ticket.ID, box.job.attempt, box.turn); note != nil &&
				note.Delivery.ID == reply.ID && note.Delivery.Status == issueReceived {
				note.Delivery.Reply = reply.Text
			}
		}
		finishIssueTurn(issue, box.job.ticket.ID, box.job.attempt, &run)
		issue.Runs[box.job.ticket.ID] = run
		return nil
	})
	if errors.Is(err, errIdle) {
		return nil
	}
	return err
}

// Also used during runner recovery, where a prior connection cannot be used.
func finishIssueTurn(issue *Issue, ticket string, attempt int, run *Run) {
	if run.IssueTurn == nil {
		return
	}
	for n := range issue.Comments {
		note := &issue.Comments[n]
		if !issueMessageMatches(note, ticket, attempt, *run.IssueTurn) {
			continue
		}
		switch note.Delivery.Status {
		case issueQueued:
			note.Delivery.Status, note.Delivery.Reason = issueRejected, "Task turn ended before sending"
		case issueSending:
			note.Delivery.Status = issueCheck
		case issueReceived:
			if note.Delivery.Reply == "" {
				note.Delivery.Status = issueReplyCheck
			}
		}
	}
	run.IssueTurn = nil
}
