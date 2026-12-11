package workspace

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/16deng/bean-agent/internal/adapter/codex"
)

// A harness exchanges one scoped request for a reply and native session ID.
// Model discovery is local to the same configured harness.
type harness interface {
	Run(context.Context, request, func(codex.TurnUpdate)) (reply, error)
	ListModels(context.Context) (string, error)
}

type reply struct {
	Session string `json:"session"`
	Text    string `json:"text"`
}

type harnessTurn func(ctx context.Context, profile Agent, dir string, req request, body []byte, observe func(codex.TurnUpdate)) (reply, error)

type localHarness struct {
	profile Agent
	turn    harnessTurn
}

func newHarness(profile Agent) (harness, error) {
	var turn harnessTurn
	switch profile.Kind {
	case "codex":
		turn = runCodex
	case "claude":
		turn = runClaude
	case "command":
		turn = runCommandHarness
	default:
		return nil, errors.New("unknown Agent runtime")
	}
	return localHarness{profile: profile, turn: turn}, nil
}

func callAgent(ctx context.Context, profile Agent, req request) (reply, error) {
	return callAgentWithUpdates(ctx, profile, req, nil)
}

func callAgentWithUpdates(ctx context.Context, profile Agent, req request, observe func(codex.TurnUpdate)) (reply, error) {
	h, err := newHarness(profile)
	if err != nil {
		return reply{}, err
	}
	return h.Run(ctx, req, observe)
}

const agentTurnTimeout = 8 * time.Minute

func agentRequestBytes(req request) ([]byte, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	if len(body) > maxResponse {
		return nil, errors.New("selected Agent context exceeds 2 MiB")
	}
	return body, nil
}

func (h localHarness) Run(parent context.Context, req request, observe func(codex.TurnUpdate)) (reply, error) {
	ctx, cancel := context.WithTimeout(parent, agentTurnTimeout)
	defer cancel()
	body, err := agentRequestBytes(req)
	if err != nil {
		return reply{}, err
	}
	dir, err := os.MkdirTemp("", "bean-agent-call-")
	if err != nil {
		return reply{}, err
	}
	defer os.RemoveAll(dir)
	return h.turn(ctx, h.profile, dir, req, body, observe)
}

func (h localHarness) ListModels(parent context.Context) (string, error) {
	argv := h.profile.ModelsArgv
	if len(argv) == 0 {
		return "", errors.New("no model-listing command configured")
	}
	dir, err := os.MkdirTemp("", "bean-model-list-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	ctx, cancel := context.WithTimeout(parent, 20*time.Second)
	defer cancel()
	output, err := runAdapter(ctx, dir, argv[0], argv[1:], nil)
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil {
		return "", err
	}
	catalog := strings.ReplaceAll(string(output), "\r\n", "\n")
	if !utf8.Valid(output) || strings.ContainsFunc(catalog, func(r rune) bool {
		return unicode.IsControl(r) && r != '\n' && r != '\t'
	}) {
		return "", errors.New("model list contains invalid terminal output")
	}
	if strings.TrimSpace(catalog) == "" {
		return "", errors.New("model-listing command returned no output")
	}
	return strings.TrimRight(catalog, "\n"), nil
}

func openWorkspaceCodex(ctx context.Context, profile Agent, dir string, req request) (*codex.Session, error) {
	canary := filepath.Join(dir, "unselected")
	if err := os.WriteFile(canary, []byte("outside selection\n"), fileMode); err != nil {
		return nil, err
	}
	return codex.Open(ctx, codex.Options{Role: req.Role, Canary: canary, Executable: profile.Command,
		Model: profile.Model, Instructions: req.Instructions, Tools: []codex.Tool{}})
}

func denyWorkspaceTool(context.Context, string, json.RawMessage) (any, error) {
	return nil, errors.New("tool is outside this session's grant")
}

func runCodex(ctx context.Context, profile Agent, dir string, req request, body []byte, observe func(codex.TurnUpdate)) (reply, error) {
	s, err := openWorkspaceCodex(ctx, profile, dir, req)
	if err != nil {
		return reply{}, err
	}
	defer s.Close()
	if req.issueInbox != nil {
		answer, err := s.TurnWithInbox(ctx, string(body), denyWorkspaceTool, req.issueInbox)
		return reply{Session: s.ID, Text: answer}, err
	}
	answer, err := s.TurnWithUpdates(ctx, string(body), denyWorkspaceTool, observe)
	return reply{Session: s.ID, Text: answer}, err
}

func runClaude(ctx context.Context, profile Agent, dir string, req request, body []byte, _ func(codex.TurnUpdate)) (reply, error) {
	cli := profile.Command
	if cli == "" {
		cli = "claude"
	}
	args := []string{"--bare", "--print", "--tools", "", "--disallowedTools", "*", "--strict-mcp-config",
		"--no-session-persistence", "--no-chrome", "--output-format", "json", "--system-prompt", req.Instructions}
	if profile.Model != "" {
		args = append(args, "--model", profile.Model)
	}
	raw, err := runAdapter(ctx, dir, cli, args, body)
	if err != nil {
		return reply{}, err
	}
	var result struct {
		Session string `json:"session_id"`
		Text    string `json:"result"`
		Failed  bool   `json:"is_error"`
	}
	if json.Unmarshal(raw, &result) != nil || result.Failed || result.Session == "" {
		return reply{}, errors.New("Claude did not return a successful native session receipt")
	}
	return reply{Session: result.Session, Text: result.Text}, nil
}

func runCommandHarness(ctx context.Context, profile Agent, dir string, _ request, body []byte, _ func(codex.TurnUpdate)) (reply, error) {
	raw, err := runAdapter(ctx, dir, profile.Command, profile.commandArgs(), body)
	if err != nil {
		return reply{}, err
	}
	var result reply
	if decode(raw, &result) != nil || result.Session == "" {
		return reply{}, errors.New("configured adapter did not return {session,text}")
	}
	return result, nil
}

func runAdapter(ctx context.Context, dir, executable string, argv []string, input []byte) ([]byte, error) {
	cmd := exec.CommandContext(ctx, executable, argv...)
	cmd.Dir = dir
	cmd.Stdin = bytes.NewReader(input)
	cmd.WaitDelay = 2 * time.Second
	out := &limitedBuffer{Limit: maxResponse}
	cmd.Stdout, cmd.Stderr = out, io.Discard
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("configured Agent CLI %s: %w", filepath.Base(executable), err)
	}
	if out.Truncated {
		return nil, errors.New("Agent response exceeds 2 MiB")
	}
	return out.Bytes(), nil
}
