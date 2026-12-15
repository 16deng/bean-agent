// Package codex drives a native Codex app-server over stdio. It uses the
// experimental dynamic tools of the tested CLI and fails closed without them.
package codex

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/16deng/bean-agent/internal/coding"
)

type Tool struct {
	Type        string `json:"type"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Schema      any    `json:"inputSchema"`
}
type Handler func(context.Context, string, json.RawMessage) (any, error)

// TurnUpdate carries a text fragment, tool state, or terminal event for the turn.
type TurnUpdate struct {
	ItemID   string
	Delta    string
	Tool     string
	Status   string
	TurnDone bool
}

// A TurnInbox only supplies input for the acknowledged turn on this connection.
// TakeInput returns a zero value when it has no input ready.
type TurnInbox interface {
	OpenTurn(context.Context, string, string) error
	TakeInput(context.Context) TurnInput
}

type InputDelivery uint8

const (
	InputUnconfirmed InputDelivery = iota
	InputReceived
	InputRejected
)

type TurnInput struct {
	Text   string
	Finish func(InputDelivery) error
}

type rpcError struct {
	method string
	code   int
}

func (e rpcError) Error() string {
	return fmt.Sprintf("Codex rejected %s (RPC %d)", e.method, e.code)
}

type packet struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  json.RawMessage `json:"error"`
	readAt time.Time
}
type Session struct {
	SelectedHash                  string
	ID, Model, Version, Role, Dir string
	cmd                           *exec.Cmd
	in                            io.WriteCloser
	enc                           *json.Encoder
	metrics                       *sessionMetrics
	rx                            chan packet
	pending                       []packet
	seq                           int
	scratch                       string
	stop                          context.CancelFunc
	nativeThread                  bool
	releaseNativeHome             func()
}
type Options struct {
	Role, Instructions, Canary string
	Source                     []byte
	Tools                      []Tool
	Executable                 string
	Model                      string
	Thread                     *ThreadState

	// ObserveTurnMetrics runs on the caller's goroutine when an attempted turn returns.
	ObserveTurnMetrics func(TurnMetrics)
}

func (s *Session) Close() {
	started := s.cmd != nil && s.cmd.Process != nil
	var stopDeadline *time.Timer
	if s.stop != nil {
		if s.nativeThread && started {
			// Give the native rollout writer time to flush after stdin closes.
			stopDeadline = time.AfterFunc(2*time.Second, s.stop)
		} else {
			s.stop()
		}
	}
	if s.in != nil {
		_ = s.in.Close()
	}
	if started {
		_ = s.cmd.Wait()
	}
	if stopDeadline != nil {
		stopDeadline.Stop()
		s.stop()
	}
	if s.scratch != "" {
		_ = os.RemoveAll(s.scratch)
	} // Fresh private MkdirTemp directory only.
	if s.releaseNativeHome != nil {
		s.releaseNativeHome()
	}
}
func Open(ctx context.Context, o Options) (s *Session, err error) {
	if runtime.GOOS != "linux" {
		return nil, errors.New("this Codex isolation configuration is verified only on Linux")
	}
	cli := o.Executable
	if cli == "" {
		cli = "codex"
	}
	cli, err = exec.LookPath(cli)
	if err != nil {
		return nil, err
	}
	cli, err = filepath.EvalSymlinks(cli)
	if err != nil {
		return nil, err
	}
	cli, err = filepath.Abs(cli)
	if err != nil {
		return nil, err
	}
	if o.Canary == "" || !filepath.IsAbs(o.Canary) {
		return nil, errors.New("a known, unselected synthetic test file is required for the access check")
	}
	if info, e := os.Lstat(o.Canary); e != nil || !info.Mode().IsRegular() {
		return nil, errors.New("unselected test file is missing")
	}
	var auth, projectAPIKey string
	if o.Thread != nil {
		if o.Role != "discussion" || len(o.Tools) != 0 || o.Source != nil {
			return nil, errors.New("persistent Codex threads are limited to tool-free main discussion")
		}
		projectAPIKey = strings.TrimSpace(os.Getenv("OPENAI_API_KEY"))
		if projectAPIKey == "" {
			return nil, errors.New("persistent Codex threads require the project OPENAI_API_KEY")
		}
	} else {
		login := os.Getenv("CODEX_HOME")
		if login == "" {
			home, err := os.UserHomeDir()
			if err != nil {
				return nil, err
			}
			login = filepath.Join(home, ".codex")
		}
		auth = filepath.Join(login, "auth.json")
		if st, e := os.Stat(auth); e != nil || !st.Mode().IsRegular() {
			return nil, errors.New("log in with the Codex CLI on this Linux account first")
		}
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		return nil, err
	}
	area := filepath.Join(cache, "bean-agent")
	if err = os.MkdirAll(area, 0700); err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp(area, "codex-")
	if err != nil {
		return nil, err
	}
	run, end := context.WithCancel(ctx)
	sess := &Session{Role: o.Role, scratch: dir, Dir: filepath.Join(dir, "work"), rx: make(chan packet, 64), stop: end}
	defer func() {
		if err != nil {
			sess.Close()
		}
	}()
	cred := filepath.Join(dir, "state")
	user := filepath.Join(dir, "home")
	for _, p := range []string{sess.Dir, user, filepath.Join(sess.Dir, "ledger")} {
		if err = os.Mkdir(p, 0700); err != nil {
			return nil, err
		}
	}
	if o.Thread != nil {
		cred = o.Thread.Dir
		sess.releaseNativeHome, err = lockNativeHome(cred, o.Thread.ResumeID == "")
		if err != nil {
			if o.Thread.ResumeID != "" {
				err = fmt.Errorf("%w: %w", ErrResumeThread, err)
			}
			return nil, err
		}
		sess.nativeThread = true
	} else {
		if err = os.Mkdir(cred, 0700); err != nil {
			return nil, err
		}
		// The trusted CLI uses its normal login. Never copy, parse or log the credential.
		// Its model tools have no environment and the permission profile denies both paths.
		if err = os.Symlink(auth, filepath.Join(cred, "auth.json")); err != nil {
			return nil, err
		}
	}
	selected := "public.txt"
	data := []byte("bean-scope-ok\n")
	if o.Source != nil {
		selected = coding.Path
		data = o.Source
		if err = os.WriteFile(filepath.Join(sess.Dir, "ledger", "range_test.go"), coding.Tests, 0600); err != nil {
			return nil, err
		}
	}
	if err = os.WriteFile(filepath.Join(sess.Dir, selected), data, 0600); err != nil {
		return nil, err
	}
	install := filepath.Dir(filepath.Dir(cli))
	// Only the installed CLI is added. Never grant an installation's whole parent
	// directory (for example /home, /opt or /usr) as a consequence of PATH layout.
	allowBin := cli
	conf := "default_permissions=\"bean\"\nproject_doc_max_bytes=0\nweb_search=\"disabled\"\n"
	if o.Thread != nil {
		conf += "model_provider=\"" + projectModelProvider + "\"\ncli_auth_credentials_store=\"ephemeral\"\n"
	}
	conf += fmt.Sprintf("[permissions.bean.filesystem]\n\":minimal\"=\"read\"\n%s=\"read\"\n%s=\"read\"\n%s=\"deny\"\n",
		strconv.Quote(allowBin), strconv.Quote(sess.Dir), strconv.Quote(cred))
	if auth != "" {
		conf += strconv.Quote(auth) + "=\"deny\"\n"
	}
	conf += "[permissions.bean.network]\nenabled=false\n"
	// A standalone installation may need its bundled sandbox helper before a tool starts.
	if helper := filepath.Join(install, "codex-resources", "bwrap"); fileExists(helper) {
		conf = strings.Replace(conf, "[permissions.bean.network]", strconv.Quote(helper)+"=\"read\"\n[permissions.bean.network]", 1)
	}
	configPath := filepath.Join(cred, "config.toml")
	if o.Thread != nil {
		err = writeNativeFile(cred, configPath, []byte(conf+projectProviderConfig))
	} else {
		err = os.WriteFile(configPath, []byte(conf), 0600)
	}
	if err != nil {
		return nil, err
	}
	env := []string{"HOME=" + user, "CODEX_HOME=" + cred, "PATH=" + filepath.Dir(cli) + ":/usr/bin:/bin", "LANG=C.UTF-8", "TERM=dumb"}
	command := func(c context.Context, args ...string) *exec.Cmd {
		cmd := exec.CommandContext(c, cli, args...)
		cmd.Dir = sess.Dir
		cmd.Env = env
		cmd.WaitDelay = 2 * time.Second
		return cmd
	}
	probe, done := context.WithTimeout(ctx, 20*time.Second)
	defer done()
	v, e := command(probe, "--version").Output()
	if e != nil {
		return nil, errors.New("cannot probe Codex version")
	}
	sess.Version = strings.TrimSpace(string(v))
	base := []string{"sandbox", "-C", sess.Dir, "-P", "bean", "--"}
	allowed, e := command(probe, append(base, "/bin/cat", filepath.Join(sess.Dir, selected))...).Output()
	if e != nil || !bytes.Equal(allowed, data) {
		return nil, errors.New("Codex sandbox did not read the selected bytes")
	}
	sum := sha256.Sum256(allowed)
	sess.SelectedHash = hex.EncodeToString(sum[:])
	denied := []string{o.Canary}
	if auth != "" {
		denied = append(denied, auth, filepath.Join(cred, "auth.json"))
	} else {
		denied = append(denied, configPath)
	}
	for _, path := range denied {
		// An unrelated sandbox startup failure must not count as a denial.
		out, e := command(probe, append(base, "/bin/sh", "-c", `if [ -r "$1" ]; then echo READABLE; else echo DENIED; fi`, "probe", path)...).Output()
		if e != nil || string(out) != "DENIED\n" {
			return nil, errors.New("Codex sandbox did not confirm the required read denial")
		}
	}
	args := []string{"app-server", "--listen", "stdio://"}
	for _, feature := range []string{"shell_tool", "unified_exec", "shell_snapshot", "apps", "plugins", "computer_use", "multi_agent", "hooks"} {
		args = append(args, "--disable", feature)
	}
	args = append(args, "--enable", "skip_host_skill_discovery")
	sess.cmd = command(run, args...)
	if o.Thread != nil {
		sess.cmd.Env = append(sess.cmd.Env, "OPENAI_API_KEY="+projectAPIKey)
	}
	stdout, e := sess.cmd.StdoutPipe()
	if e != nil {
		return nil, e
	}
	sess.in, e = sess.cmd.StdinPipe()
	if e != nil {
		return nil, e
	}
	sess.setEncoder(sess.in, o.ObserveTurnMetrics)
	// Diagnostics may contain local account paths or private model material.
	sess.cmd.Stderr = io.Discard
	if e = sess.cmd.Start(); e != nil {
		return nil, e
	}
	go func() {
		defer close(sess.rx)
		scan := bufio.NewScanner(stdout)
		scan.Buffer(make([]byte, 16384), 2<<20)
		for scan.Scan() {
			var p packet
			if sess.metrics != nil {
				p.readAt = time.Now()
			}
			if json.Unmarshal(scan.Bytes(), &p) != nil {
				continue
			}
			select {
			case sess.rx <- p:
			case <-run.Done():
				return
			}
		}
	}()
	initCtx, release := context.WithTimeout(ctx, 45*time.Second)
	defer release()
	if _, e = sess.call(initCtx, "initialize", map[string]any{"clientInfo": map[string]string{"name": "bean_agent", "title": "BeanAgent", "version": "0.1"}, "capabilities": map[string]bool{"experimentalApi": true}}); e != nil {
		return nil, e
	}
	if e = sess.enc.Encode(map[string]string{"method": "initialized"}); e != nil {
		return nil, e
	}
	if err = sess.openThread(initCtx, o); err != nil {
		return nil, err
	}
	return sess, nil
}
func fileExists(path string) bool { st, e := os.Stat(path); return e == nil && st.Mode().IsRegular() }
func (s *Session) receive(ctx context.Context) (packet, error) {
	select {
	case <-ctx.Done():
		return packet{}, ctx.Err()
	case p, ok := <-s.rx:
		if !ok {
			return p, errors.New("Codex disconnected")
		}
		return p, nil
	}
}
func (s *Session) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	s.seq++
	id := s.seq
	err := s.enc.Encode(map[string]any{"method": method, "id": id, "params": params})
	if s.metrics != nil {
		s.metrics.finishRequest(method, err == nil)
	}
	if err != nil {
		return nil, err
	}
	for {
		p, e := s.receive(ctx)
		if e != nil {
			return nil, e
		}
		if p.Method == "" && string(p.ID) == strconv.Itoa(id) {
			if len(p.Error) > 0 && string(p.Error) != "null" {
				var x struct{ Code *int }
				if json.Unmarshal(p.Error, &x) != nil || x.Code == nil {
					return nil, fmt.Errorf("invalid Codex error for %s", method)
				}
				return nil, rpcError{method: method, code: *x.Code}
			}
			return p.Result, nil
		}
		s.pending = append(s.pending, p)
		if len(s.pending) > 2048 {
			return nil, errors.New("excess Codex notifications")
		}
	}
}
func (s *Session) Turn(ctx context.Context, text string, handle Handler) (string, error) {
	return s.TurnWithUpdates(ctx, text, handle, nil)
}

// TurnWithUpdates invokes observe on the receive loop. The callback must return
// promptly so that tool calls, completion and cancellation can still be handled.
func (s *Session) TurnWithUpdates(ctx context.Context, text string, handle Handler, observe func(TurnUpdate)) (string, error) {
	return s.runTurn(ctx, text, handle, observe, nil)
}

func (s *Session) TurnWithInbox(ctx context.Context, text string, handle Handler, inbox TurnInbox) (string, error) {
	if s.nativeThread {
		return "", errors.New("a persistent main Codex thread cannot receive Issue input")
	}
	return s.runTurn(ctx, text, handle, nil, inbox)
}

func (s *Session) runTurn(ctx context.Context, text string, handle Handler, observe func(TurnUpdate), inbox TurnInbox) (string, error) {
	measurement := s.metrics.beginTurn(text)
	if measurement != nil {
		defer func() { s.metrics.observe(measurement.report) }()
	}
	params := map[string]any{"threadId": s.ID, "input": []any{map[string]string{"type": "text", "text": text}}, "environments": []any{}}
	if s.nativeThread {
		params["cwd"] = s.Dir
		params["runtimeWorkspaceRoots"] = []string{s.Dir}
		params["permissions"] = "bean"
		params["approvalPolicy"] = "never"
	}
	result, e := s.call(ctx, "turn/start", params)
	if e != nil {
		return "", e
	}
	var t struct{ Turn struct{ ID string } }
	if json.Unmarshal(result, &t) != nil || t.Turn.ID == "" {
		return "", errors.New("Codex did not return a turn ID")
	}
	var poll <-chan time.Time
	var ticker *time.Ticker
	var finishInput func() error
	if inbox != nil && inbox.OpenTurn(ctx, s.ID, t.Turn.ID) == nil {
		ticker = time.NewTicker(300 * time.Millisecond)
		defer ticker.Stop()
		defer func() {
			if finishInput != nil {
				_ = finishInput()
			}
		}()
		poll = ticker.C
	}
	var answer string
	for {
		var p packet
		if len(s.pending) > 0 {
			p = s.pending[0]
			s.pending = s.pending[1:]
		} else {
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case next, ok := <-s.rx:
				if !ok {
					return "", errors.New("Codex disconnected")
				}
				p = next
			case <-poll:
				if finishInput == nil {
					input := inbox.TakeInput(ctx)
					if input.Text == "" {
						continue
					}
					delivery := s.steerTurn(ctx, t.Turn.ID, input.Text)
					finishInput = func() error { return input.Finish(delivery) }
				}
				// Retry saving the outcome, never the input. A ledger error must
				// not terminate the active coding turn.
				if finishInput() == nil {
					finishInput = nil
					ticker.Stop()
					poll = nil
				}
				continue
			}
		}
		if measurement != nil && p.Method == "thread/tokenUsage/updated" && len(p.ID) == 0 {
			measurement.recordTokenUsage(p.Params, s.ID, t.Turn.ID)
			continue
		}
		switch p.Method {
		case "item/tool/call":
			var a struct {
				ThreadID, TurnID, Tool string
				Arguments              json.RawMessage
			}
			if json.Unmarshal(p.Params, &a) != nil {
				return "", errors.New("invalid Codex tool call")
			}
			var value any
			var err error
			if !s.nativeThread && handle != nil && a.ThreadID == s.ID && a.TurnID == t.Turn.ID {
				value, err = handle(ctx, a.Tool, a.Arguments)
			} else {
				err = errors.New("scope_denied")
			}
			payload, je := json.Marshal(value)
			if je != nil {
				return "", je
			}
			if err != nil {
				payload, _ = json.Marshal(map[string]string{"error": err.Error()})
			}
			if e = s.enc.Encode(map[string]any{"id": p.ID, "result": map[string]any{"success": err == nil, "contentItems": []any{map[string]string{"type": "inputText", "text": string(payload)}}}}); e != nil {
				return "", e
			}
		case "item/agentMessage/delta":
			if observe == nil && measurement == nil {
				continue
			}
			var d struct{ ThreadID, TurnID, ItemID, Delta string }
			if json.Unmarshal(p.Params, &d) != nil || d.ThreadID != s.ID || d.TurnID != t.Turn.ID || d.ItemID == "" || d.Delta == "" {
				continue
			}
			if measurement != nil && len(p.ID) == 0 {
				measurement.firstDelta(p)
			}
			if observe != nil {
				observe(TurnUpdate{ItemID: d.ItemID, Delta: d.Delta})
			}
		case "item/started", "item/completed":
			completed := p.Method == "item/completed"
			if !completed && observe == nil {
				continue
			}
			var i struct {
				ThreadID, TurnID string
				Item             struct{ ID, Type, Text, Status string }
			}
			if json.Unmarshal(p.Params, &i) != nil || i.ThreadID != s.ID || i.TurnID != t.Turn.ID {
				continue
			}
			if completed && i.Item.Type == "agentMessage" {
				answer = i.Item.Text
			}
			if observe != nil && i.Item.ID != "" {
				if tool, status := toolUpdate(i.Item.Type, i.Item.Status); tool != "" {
					observe(TurnUpdate{ItemID: i.Item.ID, Tool: tool, Status: status})
				}
			}
		case "turn/completed":
			var v struct {
				ThreadID string
				Turn     struct{ ID, Status string }
			}
			_ = json.Unmarshal(p.Params, &v)
			if v.ThreadID != s.ID || v.Turn.ID != t.Turn.ID {
				continue
			}
			if observe != nil {
				observe(TurnUpdate{TurnDone: true})
			}
			if v.Turn.Status != "completed" {
				return "", fmt.Errorf("Codex turn %s", v.Turn.Status)
			}
			return answer, nil
		default:
			if p.Method != "" && len(p.ID) > 0 {
				if e = s.enc.Encode(map[string]any{"id": p.ID, "error": map[string]any{"code": -32601, "message": "not enabled in this session"}}); e != nil {
					return "", e
				}
			}
		}
	}
}

func (s *Session) steerTurn(ctx context.Context, turnID, text string) InputDelivery {
	if ctx.Err() != nil {
		return InputUnconfirmed
	}
	ackCtx, stop := context.WithTimeout(ctx, 3*time.Second)
	defer stop()
	deadline, _ := ackCtx.Deadline()
	pipe, ok := s.in.(*os.File)
	if !ok || pipe.SetWriteDeadline(deadline) != nil {
		return InputUnconfirmed
	}
	defer pipe.SetWriteDeadline(time.Time{})
	result, err := s.call(ackCtx, "turn/steer", map[string]any{
		"threadId": s.ID, "expectedTurnId": turnID,
		"input": []any{map[string]string{"type": "text", "text": text}},
	})
	var receipt struct{ TurnID string }
	var rejected rpcError
	switch {
	case err == nil && json.Unmarshal(result, &receipt) == nil && receipt.TurnID == turnID:
		return InputReceived
	case errors.As(err, &rejected):
		return InputRejected
	default:
		// The write may have reached the original turn. Never send it again.
		return InputUnconfirmed
	}
}

func toolUpdate(item, status string) (string, string) {
	var label string
	switch item {
	case "commandExecution":
		label = "Command"
	case "fileChange":
		label = "File change"
	case "mcpToolCall", "dynamicToolCall":
		label = "Tool call"
	case "collabAgentToolCall":
		label = "Agent tool"
	default:
		return "", ""
	}
	switch status {
	case "inProgress":
		status = "running"
	case "completed", "failed", "declined", "interrupted":
	default:
		status = "unknown"
	}
	return label, status
}
