package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

const fileMode = 0600

type Store struct{ Dir string }

func initStore(ctx context.Context, repo, dir string, c Config) (Store, error) {
	if err := c.validate(); err != nil {
		return Store{}, err
	}
	root, err := Repository(ctx, repo)
	if err != nil {
		return Store{}, err
	}
	base, err := head(ctx, root)
	if err != nil {
		return Store{}, err
	}
	return createStore(ctx, root, dir, base, c)
}

func createStore(ctx context.Context, root, dir, base string, c Config) (Store, error) {
	for _, name := range append(append([]string(nil), c.Context...), c.Knowledge...) {
		if _, err := committed(ctx, root, base, name); err != nil {
			return Store{}, err
		}
	}
	common, err := commonGitDir(ctx, root)
	if err != nil {
		return Store{}, err
	}
	id, err := projectID(common, true)
	if err != nil {
		return Store{}, err
	}
	if dir == "" {
		dir, err = defaultProjectDir(root, id, true)
		if err != nil {
			return Store{}, err
		}
	}
	dir, err = filepath.Abs(dir)
	if err != nil {
		return Store{}, err
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(dir))
	if err != nil {
		return Store{}, err
	}
	dir = filepath.Join(parent, filepath.Base(dir))
	if !outsideRepository(root, dir) {
		return Store{}, errors.New("choose a state directory outside the repository")
	}
	if err = os.Mkdir(dir, 0700); err != nil {
		return Store{}, err
	}
	s := Store{Dir: dir}
	if err = atomicJSON(dir, s.statePath(), State{Version: 1, Repository: root, ProjectID: id, Config: c}); err != nil {
		return Store{}, err
	}
	return s, nil
}

func openStore(dir string) (Store, error) {
	if dir == "" {
		return Store{}, errors.New("supply --state DIR or set BEAN_WORKSPACE")
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return Store{}, err
	}
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		return Store{}, err
	}
	info, err := os.Stat(dir)
	if err != nil {
		return Store{}, err
	}
	if !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return Store{}, errors.New("workspace state directory must be private")
	}
	return Store{Dir: dir}, nil
}

func (s Store) statePath() string { return filepath.Join(s.Dir, "workspace.json") }

func (s Store) read() (State, error) {
	var state State
	err := readJSON(s.statePath(), &state)
	if err == nil && state.Version != 1 {
		err = errors.New("unsupported workspace state version")
	}
	return state, err
}

func (s Store) update(edit func(*State) error) error {
	return s.updateDiscussionCommand("", edit)
}

// Keep the local sender's receipt in the same durable state as the command.
func (s Store) updateDiscussionCommand(id string, edit func(*State) error) error {
	unlock, err := lock(filepath.Join(s.Dir, "state.lock"), false)
	if err != nil {
		return err
	}
	defer unlock()
	state, err := s.read()
	if err != nil {
		return err
	}
	if state.receivedDiscussion(id) {
		return errDiscussionAlreadyReceived
	}
	if err = edit(&state); err != nil {
		return err
	}
	if id != "" {
		state.DiscussionCommands = append(state.DiscussionCommands, id)
	}
	return atomicJSON(s.Dir, s.statePath(), state)
}

func readJSON(file string, into any) error {
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()
	if err = json.NewDecoder(io.LimitReader(f, 32<<20)).Decode(into); err != nil {
		return fmt.Errorf("read workspace record: %w", err)
	}
	return nil
}

func atomicJSON(dir, file string, value any) error {
	tmp, err := os.CreateTemp(dir, ".bean-")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err = json.NewEncoder(tmp).Encode(value); err == nil {
		err = tmp.Sync()
	}
	if err = errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	if err = os.Rename(tmp.Name(), file); err != nil {
		return err
	}
	fd, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer fd.Close()
	return fd.Sync()
}

func (state *State) current() (*Issue, error) {
	if len(state.Issues) == 0 {
		return nil, errors.New("no issue has been planned")
	}
	return &state.Issues[len(state.Issues)-1], nil
}

func (state *State) issue(number int) (*Issue, error) {
	if number == 0 {
		return state.current()
	}
	if number < 1 || number > len(state.Issues) || state.Issues[number-1].Number != number {
		return nil, errors.New("issue not found")
	}
	return &state.Issues[number-1], nil
}

func (state *State) addDiscussion(role, value, session string) {
	state.Discussion = append(state.Discussion, Discussion{Role: role, Text: value, At: time.Now().UTC(), Session: session})
}

func (state *State) receivedDiscussion(id string) bool {
	if id == "" {
		return false
	}
	for n := len(state.Discussion) - 1; n >= 0; n-- {
		if state.Discussion[n].MessageID == id && state.Discussion[n].Role == "user" {
			return true
		}
	}
	return slices.Contains(state.DiscussionCommands, id)
}

func (s Store) putPlan(prior *State, base string, proposal Proposal, planner string) (Issue, error) {
	var result Issue
	err := s.update(func(state *State) error {
		if digest(state.Config) != digest(prior.Config) {
			return errors.New("agent configuration changed while drafting; request a new plan")
		}
		if latest, _ := state.current(); latest != nil && latest.Approved && !latest.Accepted && latest.Phase != "closed" {
			return errors.New("finish or close the current approved issue first")
		}
		if err := proposal.validate(state.Config); err != nil {
			return err
		}
		plan := Plan{Proposal: proposal, Base: base, Config: state.Config}
		result = Issue{Number: len(state.Issues) + 1, Digest: digest(plan), Plan: plan, Planner: planner, Phase: "draft", Runs: make(map[string]Run)}
		state.Issues = append(state.Issues, result)
		return nil
	})
	return result, err
}

func (s Store) approve(ctx context.Context, sha string) error {
	return s.approveDiscussionCommand(ctx, sha, "")
}

var (
	errApprovalDigest   = errors.New("approval requires the current exact plan digest")
	errApprovalRecorded = errors.New("the plan was already approved")
)

func (s Store) approveDiscussionCommand(ctx context.Context, sha, id string) error {
	return s.recordPlanApproval(ctx, nil, sha, id)
}

func (s Store) recordPlanApproval(ctx context.Context, number *int, sha, id string) error {
	if number != nil && *number < 1 {
		return errApprovalDigest
	}
	return s.updateDiscussionCommand(id, func(state *State) error {
		issue, err := state.current()
		if err != nil {
			if number != nil {
				return errApprovalDigest
			}
			return err
		}
		if number != nil {
			pinned, lookupErr := state.issue(*number)
			if lookupErr != nil || issue != pinned {
				return errApprovalDigest
			}
		}
		if sha != issue.Digest || digest(issue.Plan) != sha {
			return errApprovalDigest
		}
		if issue.Approved && issue.Phase != "closed" {
			if number != nil {
				return errApprovalRecorded
			}
			return nil
		}
		if issue.Phase != "draft" || digest(state.Config) != digest(issue.Plan.Config) {
			return errors.New("draft or configuration changed; create a new draft")
		}
		if err := state.verifyExecutionProject(ctx); err != nil {
			return err
		}
		base, err := head(ctx, state.Repository)
		if err != nil {
			return err
		}
		if base != issue.Plan.Base {
			return errors.New("Git HEAD changed; draft again against the new commit")
		}
		issue.Approved, issue.Phase = true, "working"
		for _, task := range issue.Plan.Tickets {
			issue.Runs[task.ID] = Run{Status: "queued"}
		}
		return nil
	})
}

func (s Store) artifactPath(issue int, ticket string, attempt int, name string) string {
	return filepath.Join(s.Dir, "deliveries", strconv.Itoa(issue), ticket, strconv.Itoa(attempt), name+".json")
}

func (s Store) saveArtifact(issue int, ticket string, attempt int, name string, value any) error {
	file := s.artifactPath(issue, ticket, attempt, name)
	dir := filepath.Dir(file)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	if info, err := os.Stat(file); err == nil && info.Mode().IsRegular() {
		return errors.New("the attempt already has an immutable receipt")
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return atomicJSON(dir, file, value)
}

func (s Store) candidate(i *Issue, ticket string, attempt int, expected string) (Candidate, error) {
	var c Candidate
	err := readJSON(s.artifactPath(i.Number, ticket, attempt, "candidate"), &c)
	if err == nil && (c.Plan != i.Digest || c.Ticket != ticket || c.Attempt != attempt ||
		(expected != "" && expected != digest(c))) {
		err = errors.New("candidate digest or attempt does not match its receipt")
	}
	return c, err
}

func (s Store) accept(id int, sha string) error {
	return s.acceptDiscussionCommand(id, sha, "")
}

var (
	errAcceptanceDigest   = errors.New("acceptance requires the exact final tested digest")
	errAcceptanceRecorded = errors.New("the delivery was already accepted")
)

func (s Store) acceptDiscussionCommand(issue int, sha, id string) error {
	return s.recordDeliveryAcceptance(issue, sha, id, false)
}

func (s Store) recordDeliveryAcceptance(issue int, sha, id string, pendingOnly bool) error {
	return s.updateDiscussionCommand(id, func(state *State) error {
		i, err := state.issue(issue)
		if err != nil {
			return err
		}
		if sha == "" || i.Final != sha || (i.Phase != "awaiting_acceptance" && i.Phase != "accepted") {
			return errAcceptanceDigest
		}
		if pendingOnly && (i.Accepted || i.Phase == "accepted") {
			return errAcceptanceRecorded
		}
		candidate, err := s.candidate(i, "integration", 1, sha)
		if err != nil {
			return err
		}
		if !allPassed(candidate.Tests) {
			return errors.New("the final test suite did not pass")
		}
		i.Phase, i.Accepted = "accepted", true
		return nil
	})
}

func (s Store) comment(issue int, ticket, body string) error {
	return s.commentDiscussionCommand(issue, ticket, body, "")
}

func (s Store) commentDiscussionCommand(issue int, ticket, body, id string) error {
	if strings.TrimSpace(body) == "" || len(body) > 8192 {
		return errors.New("enter a comment of at most 8192 bytes")
	}
	return s.updateDiscussionCommand(id, func(state *State) error {
		i, err := state.issue(issue)
		if err != nil {
			return err
		}
		if ticket != "" {
			found := false
			for _, proposed := range i.Plan.Tickets {
				found = found || proposed.ID == ticket
			}
			if !found {
				return errors.New("task not found")
			}
		}
		mentions := make(map[string]bool)
		for _, word := range strings.Fields(body) {
			name, ok := strings.CutPrefix(strings.TrimRight(word, ",.!?:;，。！？"), "@")
			if _, exists := state.Config.Agents[name]; ok && exists {
				mentions[name] = true
			}
		}
		i.Comments = append(i.Comments, Comment{Ticket: ticket, Text: body, Mentions: sortedKeys(mentions), At: time.Now().UTC()})
		return nil
	})
}
