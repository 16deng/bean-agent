package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/16deng/bean-agent/internal/adapter/codex"
)

var errMainChatChanged = errors.New("Codex session changed or ended. Check the draft and send again")

// A main chat belongs to one workbench. Its native thread stays in memory and
// is never loaded from an ID in the discussion history.
type mainChat struct {
	project, repository string
	session             *codex.Session
	scope, history      string
}

func (m *mainChat) close() {
	if m != nil && m.session != nil {
		m.session.Close()
		m.session = nil
	}
}

func mainChatScope(state *State, base string) string {
	scope := struct {
		Project, Repository, Base  string
		Config                     Config
		Issue                      int
		Plan, Goal, Phase, Summary string
	}{Project: state.ProjectID, Repository: state.Repository, Base: base, Config: state.Config}
	if issue, _ := state.current(); issue != nil {
		scope.Issue, scope.Plan, scope.Goal = issue.Number, issue.Digest, issue.Plan.Goal
		scope.Phase, scope.Summary = issue.Phase, issue.Summary
	}
	return digest(scope)
}

func (m *mainChat) open(ctx context.Context, profile Agent, req request) error {
	dir, err := os.MkdirTemp("", "bean-agent-call-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	m.session, err = openWorkspaceCodex(ctx, profile, dir, req)
	return err
}

func (s Store) discussMainChat(parent context.Context, main *mainChat, state State, profile Agent, message, id string,
	received func(bool), observe func(codex.TurnUpdate)) (string, error) {
	keep := false
	defer func() {
		if !keep {
			main.close()
		}
	}()
	if state.receivedDiscussion(id) {
		return "", errDiscussionAlreadyReceived
	}
	ctx, cancel := context.WithTimeout(parent, agentTurnTimeout)
	defer cancel()
	if err := state.verifyExecutionProject(ctx); err != nil {
		return "", err
	}
	base, err := head(ctx, state.Repository)
	if err != nil {
		return "", err
	}
	scope, history := mainChatScope(&state, base), digest(state.Discussion)
	if main.session != nil && (scope != main.scope || history != main.history || !main.session.CanContinue(profile.Command)) {
		return "", errMainChatChanged
	}

	entry := Discussion{Role: "user", Text: message, At: time.Now().UTC()}
	wireText, limited := message, false
	cold := main.session == nil
	var seed request
	if cold {
		seed, err = discussionRequest(ctx, state, base, nil)
		if err != nil {
			return "", err
		}
		if err := main.open(parent, profile, seed); err != nil {
			return "", err
		}
	}
	authority := digest([2]string{scope, main.session.LaunchIdentity()})
	if cold {
		previous := make([]Discussion, 0, len(state.Discussion)+1)
		for _, row := range state.Discussion {
			if row.ContextScope == authority && !row.ReplyPending {
				previous = append(previous, row)
			}
		}
		seed.Discussion = recentDiscussion(append(previous, entry))
		limited = len(seed.Discussion) != len(state.Discussion)+1
		body, err := agentRequestBytes(seed)
		if err != nil {
			return "", err
		}
		wireText = string(body)
	}
	// Keep the original draft until startup and its permission recheck complete.
	// Only an accepted message can proceed to the native turn.
	err = s.update(func(current *State) error {
		if err := current.verifyExecutionProject(ctx); err != nil {
			return err
		}
		currentBase, err := head(ctx, current.Repository)
		if err != nil {
			return err
		}
		if scope != mainChatScope(current, currentBase) || history != digest(current.Discussion) ||
			!main.session.CanContinue(profile.Command) {
			return errMainChatChanged
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		entry.MessageID, entry.ReplyPending = id, true
		current.Discussion = append(current.Discussion, entry)
		history = digest(current.Discussion)
		return nil
	})
	if err != nil {
		return "", err
	}
	if received != nil {
		received(limited)
	}
	answer, err := main.session.TurnWithUpdates(ctx, wireText, denyWorkspaceTool, observe)
	if err != nil {
		return "", fmt.Errorf("Codex reply needs check: %w", err)
	}
	if strings.TrimSpace(answer) == "" || len(answer) > 32768 {
		return "", errors.New("Codex returned an empty or oversized reply")
	}
	err = s.update(func(current *State) error {
		if current.ProjectID != state.ProjectID || current.Repository != state.Repository ||
			digest(current.Discussion) != history {
			return errors.New("the saved discussion changed before the Codex reply could be recorded")
		}
		last := &current.Discussion[len(current.Discussion)-1]
		last.ReplyPending, last.ContextScope = false, authority
		current.addDiscussion("main", answer, main.session.ID)
		current.Discussion[len(current.Discussion)-1].ContextScope = authority
		history = digest(current.Discussion)
		return nil
	})
	if err == nil {
		main.scope, main.history = scope, history
		keep = true
	}
	return answer, err
}
