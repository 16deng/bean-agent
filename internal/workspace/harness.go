package workspace

import (
	"bufio"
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

func (h localHarness) Run(parent context.Context, req request, observe func(codex.TurnUpdate)) (reply, error) {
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

func runCodex(ctx context.Context, profile Agent, dir string, req request, body []byte, observe func(codex.TurnUpdate)) (reply, error) {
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
	if req.issueInbox != nil {
		answer, err := s.TurnWithInbox(ctx, string(body), handle, req.issueInbox)
		return reply{Session: s.ID, Text: answer}, err
	}
	answer, err := s.TurnWithUpdates(ctx, string(body), handle, observe)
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

type commandStreamEvent struct {
	Type    string `json:"type"`
	ItemID  string `json:"item_id,omitempty"`
	Delta   string `json:"delta,omitempty"`
	Tool    string `json:"tool,omitempty"`
	Status  string `json:"status,omitempty"`
	Session string `json:"session,omitempty"`
	Text    string `json:"text,omitempty"`
}

func runCommandHarness(ctx context.Context, profile Agent, dir string, _ request, body []byte, observe func(codex.TurnUpdate)) (reply, error) {
	if profile.Protocol == "ndjson" {
		return runCommandNDJSON(ctx, profile, dir, body, observe)
	}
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

func runCommandNDJSON(ctx context.Context, profile Agent, dir string, body []byte, observe func(codex.TurnUpdate)) (reply, error) {
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(runCtx, profile.Command, profile.commandArgs()...)
	cmd.Dir = dir
	cmd.Stdin = bytes.NewReader(body)
	cmd.Stderr = io.Discard
	cmd.WaitDelay = 2 * time.Second
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return reply{}, err
	}
	if err := cmd.Start(); err != nil {
		return reply{}, fmt.Errorf("configured Agent CLI %s: %w", filepath.Base(profile.Command), err)
	}

	reader := bufio.NewReader(io.LimitReader(stdout, maxResponse+1))
	var (
		total     int
		hasFinal  bool
		result    reply
		streamErr error
	)
	for {
		line, readErr := reader.ReadBytes('\n')
		total += len(line)
		if total > maxResponse {
			streamErr = errors.New("Agent response exceeds 2 MiB")
			cancel()
			break
		}
		if len(bytes.TrimSpace(line)) > 0 {
			var ev commandStreamEvent
			if err := decode(line, &ev); err != nil {
				streamErr = errors.New("configured adapter emitted an invalid NDJSON event")
				cancel()
				break
			}
			if hasFinal {
				streamErr = errors.New("configured adapter emitted an event after final")
				cancel()
				break
			}
			switch ev.Type {
			case "delta":
				if ev.Tool != "" || ev.Status != "" || ev.Session != "" || ev.Text != "" {
					streamErr = errors.New("configured adapter emitted invalid fields on delta event")
					cancel()
				} else if observe != nil {
					itemID := ev.ItemID
					if itemID == "" {
						itemID = "reply"
					}
					observe(codex.TurnUpdate{ItemID: itemID, Delta: ev.Delta})
				}
			case "status":
				if ev.Tool == "" || ev.ItemID != "" || ev.Delta != "" || ev.Session != "" || ev.Text != "" {
					streamErr = errors.New("configured adapter emitted invalid fields on status event")
					cancel()
				} else if observe != nil {
					observe(codex.TurnUpdate{Tool: ev.Tool, Status: ev.Status})
				}
			case "final":
				if ev.Session == "" || ev.ItemID != "" || ev.Delta != "" || ev.Tool != "" || ev.Status != "" {
					streamErr = errors.New("configured adapter emitted an invalid final event")
					cancel()
				} else {
					hasFinal = true
					result = reply{Session: ev.Session, Text: ev.Text}
				}
			default:
				streamErr = errors.New("configured adapter emitted an unknown NDJSON event type")
				cancel()
			}
			if streamErr != nil {
				break
			}
		}
		if readErr != nil {
			if !errors.Is(readErr, io.EOF) {
				streamErr = readErr
				cancel()
			}
			break
		}
	}

	waitErr := cmd.Wait()
	if ctx.Err() != nil {
		return reply{}, fmt.Errorf("configured Agent CLI %s: %w", filepath.Base(profile.Command), ctx.Err())
	}
	if streamErr != nil {
		return reply{}, streamErr
	}
	if waitErr != nil {
		return reply{}, fmt.Errorf("configured Agent CLI %s: %w", filepath.Base(profile.Command), waitErr)
	}
	if !hasFinal {
		return reply{}, errors.New("configured adapter did not emit a final NDJSON event")
	}
	if observe != nil {
		observe(codex.TurnUpdate{TurnDone: true})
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
