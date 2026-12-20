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
	"time"

	"github.com/16deng/bean-agent/internal/adapter/codex"
)

type harness interface {
	Run(context.Context, request) (reply, error)
	ListModels(context.Context) (string, error)
}

type reply struct {
	Session string `json:"session"`
	Text    string `json:"text"`
}

type localHarness struct {
	profile Agent
}

func newHarness(profile Agent) (harness, error) {
	switch profile.Kind {
	case "codex", "claude", "command":
		return localHarness{profile: profile}, nil
	default:
		return nil, errors.New("unknown Agent runtime")
	}
}

func callAgent(ctx context.Context, profile Agent, req request) (reply, error) {
	h, err := newHarness(profile)
	if err != nil {
		return reply{}, err
	}
	return h.Run(ctx, req)
}

func (h localHarness) Run(parent context.Context, req request) (reply, error) {
	ctx, cancel := context.WithTimeout(parent, 8*time.Minute)
	defer cancel()
	body, err := json.Marshal(req)
	if err != nil {
		return reply{}, err
	}
	if len(body) > maxResponse {
		return reply{}, errors.New("selected Agent context exceeds 2 MiB")
	}
	dir, err := os.MkdirTemp("", "bean-agent-call-")
	if err != nil {
		return reply{}, err
	}
	defer os.RemoveAll(dir)
	switch h.profile.Kind {
	case "codex":
		return runCodex(ctx, h.profile, dir, req, body)
	case "claude":
		return runClaude(ctx, h.profile, dir, req, body)
	default:
		return runCommandHarness(ctx, h.profile, dir, body)
	}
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
	if err != nil {
		return "", err
	}
	return string(output), nil
}

func runCodex(ctx context.Context, profile Agent, dir string, req request, body []byte) (reply, error) {
	canary := filepath.Join(dir, "unselected")
	if err := os.WriteFile(canary, []byte("outside selection\n"), fileMode); err != nil {
		return reply{}, err
	}
	s, err := codex.Open(ctx, codex.Options{Role: req.Role, Canary: canary, Executable: profile.Command,
		Model: profile.Model, Instructions: req.Instructions, Tools: []codex.Tool{}})
	if err != nil {
		return reply{}, err
	}
	defer s.Close()
	handle := func(context.Context, string, json.RawMessage) (any, error) {
		return nil, errors.New("tool is outside this session's grant")
	}
	answer, err := s.TurnWithUpdates(ctx, string(body), handle, nil)
	return reply{Session: s.ID, Text: answer}, err
}

func runClaude(ctx context.Context, profile Agent, dir string, req request, body []byte) (reply, error) {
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

func runCommandHarness(ctx context.Context, profile Agent, dir string, body []byte) (reply, error) {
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
