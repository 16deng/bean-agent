package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

var errIdle = errors.New("no state change")
var errWorkspaceLocked = errors.New("workspace operation is already running")

type completion struct {
	job job
	err error
}

func (s Store) run(parent context.Context, once bool) error {
	unlock, err := lock(filepath.Join(s.Dir, "runner.lock"), true)
	if err != nil {
		return err
	}
	defer unlock()
	return s.runLocked(parent, once)
}

func (s Store) runLocked(parent context.Context, once bool) error {
	if err := s.verifyExecutionProject(parent); err != nil {
		return err
	}
	if err := s.recover(); err != nil {
		return err
	}
	ctx, stop := context.WithCancel(parent)
	var workers sync.WaitGroup
	defer func() {
		stop()
		workers.Wait()
	}()
	done := make(chan completion, 8)
	timer := time.NewTicker(300 * time.Millisecond)
	defer timer.Stop()
	running := 0
	for {
		jobs, err := s.claim(ctx, running)
		if err != nil {
			return err
		}
		for _, j := range jobs {
			workers.Add(1)
			running++
			go func(job job) {
				defer workers.Done()
				err := s.execute(ctx, job)
				select {
				case done <- completion{job: job, err: err}:
				case <-ctx.Done():
				}
			}(j)
		}
		if once && running == 0 {
			return nil
		}
		select {
		case result := <-done:
			running--
			if err = s.finish(result); err != nil {
				return err
			}
		case <-timer.C:
		case <-ctx.Done():
			return nil
		}
	}
}

func (s Store) claim(ctx context.Context, running int) ([]job, error) {
	var jobs []job
	err := s.update(func(state *State) error {
		i, _ := state.current()
		if i == nil || !i.Approved {
			return errIdle
		}
		switch i.Phase {
		case "summary_pending":
			i.Phase = "summarizing"
			jobs = append(jobs, job{phase: i.Phase, ticket: Ticket{ID: "integration"}, attempt: 1})
		case "working":
			slots := i.Plan.Config.Parallelism - running
			if slots < 1 {
				return errIdle
			}
			allReady := true
			for _, task := range i.Plan.Tickets {
				run := i.Runs[task.ID]
				allReady = allReady && run.Status == "ready"
				if len(jobs) == slots || !i.canClaim(task) {
					continue
				}
				if run.Status == "queued" {
					run.Status = "running"
					run.Attempts = append(run.Attempts, Attempt{Number: len(run.Attempts) + 1, Started: time.Now().UTC()})
				} else {
					run.Status = "reviewing"
				}
				run.Reason = ""
				i.Runs[task.ID] = run
				jobs = append(jobs, job{phase: run.Status, ticket: task, attempt: run.Attempts[len(run.Attempts)-1].Number})
			}
			if allReady && running == 0 {
				i.Phase = "integrating"
				jobs = append(jobs, job{phase: i.Phase, ticket: Ticket{ID: "integration"}, attempt: 1})
			}
		}
		if len(jobs) == 0 {
			return errIdle
		}
		if err := state.verifyExecutionProject(ctx); err != nil {
			return err
		}
		for n := range jobs {
			jobs[n].issue, jobs[n].repo = *i, state.Repository
		}
		return nil
	})
	if errors.Is(err, errIdle) {
		err = nil
	}
	if err != nil {
		return nil, err
	}
	return jobs, err
}

func (i *Issue) canClaim(task Ticket) bool {
	run := i.Runs[task.ID]
	if run.Status != "queued" && run.Status != "review" {
		return false
	}
	for _, dep := range task.Depends {
		if i.Runs[dep].Status != "ready" {
			return false
		}
	}
	return true
}

func (i *Issue) needsRunner() bool {
	if i == nil || !i.Approved {
		return false
	}
	switch i.Phase {
	case "integrating", "summary_pending", "summarizing":
		return true
	case "working":
		allReady := true
		for _, task := range i.Plan.Tickets {
			run := i.Runs[task.ID]
			if run.Status == "running" || run.Status == "reviewing" || i.canClaim(task) {
				return true
			}
			allReady = allReady && run.Status == "ready"
		}
		return allReady
	default:
		return false
	}
}

func (s Store) finish(result completion) error {
	return s.update(func(state *State) error {
		i, err := state.issue(result.job.issue.Number)
		if err != nil || i.Digest != result.job.issue.Digest {
			return errors.New("work receipt does not match the issue")
		}
		return s.record(i, result.job.phase, result.job.ticket.ID, result.job.attempt, result.err)
	})
}

func (s Store) recover() error {
	return s.update(func(state *State) error {
		i, _ := state.current()
		if i == nil || !i.Approved {
			return nil
		}
		interrupted := errors.New("execution was interrupted; check the attempt before retrying")
		switch i.Phase {
		case "integrating", "summarizing":
			return s.record(i, i.Phase, "integration", 1, interrupted)
		case "working":
			for _, task := range i.Plan.Tickets {
				run := i.Runs[task.ID]
				if run.Status == "running" || run.Status == "reviewing" {
					if err := s.record(i, run.Status, task.ID, run.Attempts[len(run.Attempts)-1].Number, interrupted); err != nil {
						return err
					}
				}
			}
		}
		return nil
	})
}

func (s Store) record(i *Issue, phase, task string, number int, workerErr error) error {
	if task == "integration" {
		return s.recordIntegration(i, phase, workerErr)
	}
	run := i.Runs[task]
	if len(run.Attempts) == 0 || run.Attempts[len(run.Attempts)-1].Number != number || run.Status != phase {
		return errors.New("work receipt is from a stale attempt")
	}
	attempt := &run.Attempts[len(run.Attempts)-1]
	var err error
	switch phase {
	case "running":
		var c Candidate
		if c, err = s.candidate(i, task, number, ""); err == nil {
			attempt.Candidate, attempt.Worker = digest(c), c.Session
			attempt.Received = time.Now().UTC()
			if allPassed(c.Tests) {
				run.Status = "review"
			} else {
				run.consumeRevision(i, "project checks failed; see the candidate's test receipt")
			}
		}
	case "reviewing":
		var v Review
		err = readJSON(s.artifactPath(i.Number, task, number, "review"), &v)
		if err == nil && (v.Digest != attempt.Candidate || v.Session == "" || v.Session == attempt.Worker ||
			(v.Verdict != "approve" && v.Verdict != "revise")) {
			err = errors.New("review receipt does not match this attempt")
		}
		if err == nil {
			attempt.Review = &v
			if v.Verdict == "approve" {
				run.Status = "ready"
			} else {
				run.consumeRevision(i, v.Reason)
			}
		}
	default:
		return errors.New("unknown work receipt")
	}
	if err != nil {
		run.Status, run.Reason = "needs_check", resultError(err, workerErr)
		attempt.Notes = run.Reason
	}
	i.Runs[task] = run
	return nil
}

func (r *Run) consumeRevision(i *Issue, reason string) {
	r.Reason = reason
	r.Attempts[len(r.Attempts)-1].Notes = reason
	if len(r.Attempts) <= i.Plan.Config.Revisions {
		r.Status = "queued"
	} else {
		r.Status = "blocked"
	}
}

func (s Store) recordIntegration(i *Issue, phase string, runErr error) error {
	if i.Phase != phase {
		return errors.New("integration receipt is from a stale issue phase")
	}
	switch phase {
	case "integrating":
		c, err := s.candidate(i, "integration", 1, "")
		if err != nil {
			i.Phase, i.Reason = "needs_check", resultError(err, runErr)
		} else {
			i.Final = digest(c)
			if allPassed(c.Tests) {
				i.Phase, i.Reason = "summary_pending", ""
			} else {
				i.Phase, i.Reason = "blocked", "combined project checks failed; open the final candidate for details"
			}
		}
	case "summarizing":
		var r reply
		err := readJSON(s.artifactPath(i.Number, "integration", 1, "summary"), &r)
		i.Phase = "awaiting_acceptance"
		if err != nil {
			i.Reason = "main Agent summary unavailable: " + resultError(err, runErr)
		} else {
			i.Summary, i.SummarySession, i.Reason = r.Text, r.Session, ""
		}
	default:
		return errors.New("unknown integration phase")
	}
	return nil
}

func resultError(record, execution error) string {
	if errors.Is(record, os.ErrNotExist) && execution != nil {
		return execution.Error()
	}
	return record.Error()
}

func (s Store) retry(task, evidence string) error {
	return s.retryDiscussionCommand(task, evidence, "")
}

func (s Store) retryDiscussionCommand(task, evidence, id string) error {
	if strings.TrimSpace(evidence) == "" || len(evidence) > 8192 {
		return errors.New("record how you checked the previous attempt")
	}
	return s.updateDiscussionCommand(id, func(state *State) error {
		i, err := state.current()
		if err != nil {
			return err
		}
		if task == "integration" && i.Phase == "needs_check" && i.Final == "" {
			i.Phase, i.Reason = "working", evidence
			return nil
		}
		r, exists := i.Runs[task]
		if !exists || i.Phase != "working" || (r.Status != "needs_check" && r.Status != "blocked") || len(r.Attempts) == 0 {
			return fmt.Errorf("%s is not a blocked or uncertain task", task)
		}
		a := &r.Attempts[len(r.Attempts)-1]
		a.Notes = strings.TrimSpace(a.Notes + "\nOperator check: " + evidence)
		r.Status, r.Reason = "queued", ""
		if a.Candidate != "" && a.Review == nil && r.Attempts[len(r.Attempts)-1].Worker != "" {
			c, err := s.candidate(i, task, a.Number, a.Candidate)
			if err != nil {
				return err
			}
			if allPassed(c.Tests) {
				r.Status = "review"
			}
		}
		i.Runs[task] = r
		return nil
	})
}

func (s Store) closeIssue() error {
	return s.update(func(state *State) error {
		i, err := state.current()
		if err != nil {
			return err
		}
		if i.Phase == "integrating" || i.Phase == "summarizing" || i.Accepted {
			return errors.New("the issue is executing or already accepted")
		}
		for _, run := range i.Runs {
			if run.Status == "running" || run.Status == "reviewing" || run.Status == "needs_check" {
				return errors.New("resolve active or uncertain attempts before closing")
			}
		}
		i.Phase = "closed"
		return nil
	})
}
