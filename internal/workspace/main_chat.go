package workspace

import (
	"context"
	"errors"
	"os"

	"github.com/16deng/bean-agent/internal/adapter/codex"
)

var errMainChatChanged = errors.New("Codex session changed or ended")

// A main chat belongs to one workbench. Its native thread stays in memory and
// is never loaded from an ID in the discussion history.
type mainChat struct {
	project, repository string
	session             *codex.Session
	scope, history      string
	first               int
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

func (m *mainChat) mayContinue(state *State, scope string, profile Agent) bool {
	return m.scope == scope && m.first <= len(state.Discussion) &&
		m.history == digest(state.Discussion[m.first:]) && m.session.CanContinue(profile.Command)
}

func (s Store) verifyMainChatInput(ctx context.Context, scope string, first int, history string) error {
	state, err := s.read()
	if err != nil {
		return err
	}
	if err := state.verifyExecutionProject(ctx); err != nil {
		return err
	}
	base, err := head(ctx, state.Repository)
	if err != nil {
		return err
	}
	if scope != mainChatScope(&state, base) || first > len(state.Discussion) || history != digest(state.Discussion[first:]) {
		return errMainChatChanged
	}
	return nil
}

func (m *mainChat) turn(parent context.Context, profile Agent, req *request, text string,
	guard func(context.Context) error, observe func(codex.TurnUpdate)) (reply, error) {
	ctx, cancel := context.WithTimeout(parent, agentTurnTimeout)
	defer cancel()
	if m.session == nil {
		body, err := agentRequestBytes(*req)
		if err != nil {
			return reply{}, err
		}
		dir, err := os.MkdirTemp("", "bean-agent-call-")
		if err != nil {
			return reply{}, err
		}
		defer os.RemoveAll(dir)
		m.session, err = openWorkspaceCodex(parent, profile, dir, *req)
		if err != nil {
			return reply{}, err
		}
		text = string(body)
	}
	if err := guard(ctx); err != nil {
		return reply{}, err
	}
	if !m.session.CanContinue(profile.Command) {
		return reply{}, errMainChatChanged
	}
	answer, err := m.session.TurnWithUpdates(ctx, text, denyWorkspaceTool, observe)
	return reply{Session: m.session.ID, Text: answer}, err
}
