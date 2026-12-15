//go:build linux

package mux

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/project"
)

const muxSocketEnv = "BEAN_MUX_SOCKET"

type bridgeRequest struct {
	Action string        `json:"action"`
	Plan   *DispatchPlan `json:"plan,omitempty"`
}

type bridgeResponse struct {
	OK    bool          `json:"ok"`
	Plan  *DispatchPlan `json:"plan,omitempty"`
	Error string        `json:"error,omitempty"`
}

// BridgeServer exposes the unified local Unix-socket control bridge so any main
// conversation CLI can submit dispatch plans to the active bean mux TUI.
type BridgeServer struct {
	dir      string
	socket   string
	listener *net.UnixListener
	backend  DispatchBackend
	onUpdate func()
	done     chan struct{}
}

func StartBridgeServer(backend DispatchBackend, onUpdate func()) (*BridgeServer, error) {
	dir, err := os.MkdirTemp("", "bean-mux-ctl-")
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(dir, 0700); err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}
	sockPath := filepath.Join(dir, "mux.sock")
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: sockPath, Net: "unix"})
	if err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}
	if err := os.Chmod(sockPath, 0600); err != nil {
		_ = listener.Close()
		_ = os.RemoveAll(dir)
		return nil, err
	}
	b := &BridgeServer{
		dir:      dir,
		socket:   sockPath,
		listener: listener,
		backend:  backend,
		onUpdate: onUpdate,
		done:     make(chan struct{}),
	}
	go b.acceptLoop()
	return b, nil
}

func (b *BridgeServer) SocketPath() string {
	return b.socket
}

func (b *BridgeServer) Close() {
	_ = b.listener.Close()
	<-b.done
	_ = os.RemoveAll(b.dir)
}

func (b *BridgeServer) acceptLoop() {
	defer close(b.done)
	for {
		conn, err := b.listener.AcceptUnix()
		if err != nil {
			return
		}
		go b.handleConn(conn)
	}
}

func (b *BridgeServer) handleConn(conn *net.UnixConn) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	var req bridgeRequest
	dec := json.NewDecoder(io.LimitReader(conn, 256<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		_ = json.NewEncoder(conn).Encode(bridgeResponse{Error: "invalid request JSON"})
		return
	}
	switch req.Action {
	case "submit_plan":
		if req.Plan == nil {
			_ = json.NewEncoder(conn).Encode(bridgeResponse{Error: "missing plan payload"})
			return
		}
		submitted, err := b.backend.SubmitPlan(*req.Plan)
		if err != nil {
			_ = json.NewEncoder(conn).Encode(bridgeResponse{Error: err.Error()})
			return
		}
		if b.onUpdate != nil {
			b.onUpdate()
		}
		_ = json.NewEncoder(conn).Encode(bridgeResponse{OK: true, Plan: &submitted})
	default:
		_ = json.NewEncoder(conn).Encode(bridgeResponse{Error: fmt.Sprintf("unknown bridge action %q", req.Action)})
	}
}

// SubmitPlanToSocket sends a validated DispatchPlan to a running bean mux bridge.
func SubmitPlanToSocket(socketPath string, plan DispatchPlan) (DispatchPlan, error) {
	if strings.TrimSpace(socketPath) == "" {
		return DispatchPlan{}, errors.New("BEAN_MUX_SOCKET is not set; run inside bean mux")
	}
	if err := plan.Validate(); err != nil {
		return DispatchPlan{}, err
	}
	conn, err := net.DialTimeout("unix", socketPath, 3*time.Second)
	if err != nil {
		return DispatchPlan{}, fmt.Errorf("connect bean mux bridge: %w", err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	if err := json.NewEncoder(conn).Encode(bridgeRequest{Action: "submit_plan", Plan: &plan}); err != nil {
		return DispatchPlan{}, err
	}
	var resp bridgeResponse
	if err := json.NewDecoder(io.LimitReader(conn, 256<<10)).Decode(&resp); err != nil {
		return DispatchPlan{}, fmt.Errorf("decode bridge reply: %w", err)
	}
	if !resp.OK || resp.Plan == nil {
		if resp.Error == "" {
			resp.Error = "bridge rejected plan"
		}
		return DispatchPlan{}, errors.New(resp.Error)
	}
	return *resp.Plan, nil
}

// dispatchCommand implements `bean mux dispatch [--socket PATH] [--file PATH]`.
func dispatchCommand(args []string, input io.Reader, output io.Writer) error {
	socketPath := os.Getenv(muxSocketEnv)
	var filePath string
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "-h", "--help":
			fmt.Fprintln(output, "usage: bean mux dispatch [--socket PATH] [--file PATH] < plan.json")
			return nil
		case "--socket":
			if i+1 >= len(args) {
				return errors.New("--socket requires a path")
			}
			i++
			socketPath = args[i]
		case "--file":
			if i+1 >= len(args) {
				return errors.New("--file requires a path")
			}
			i++
			filePath = args[i]
		default:
			return fmt.Errorf("unknown dispatch argument %q", args[i])
		}
	}
	var raw []byte
	var err error
	if filePath != "" {
		raw, err = os.ReadFile(filePath)
	} else {
		if input == nil {
			return errors.New("no plan JSON provided on stdin")
		}
		raw, err = io.ReadAll(io.LimitReader(input, 256<<10))
	}
	if err != nil {
		return err
	}
	var plan DispatchPlan
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&plan); err != nil {
		return fmt.Errorf("invalid plan JSON: %w", err)
	}
	submitted, err := SubmitPlanToSocket(socketPath, plan)
	if err != nil {
		return err
	}
	return json.NewEncoder(output).Encode(submitted)
}

// LoadProjectBinding reads the RD-01 project binding from the repository's Git common dir.
func LoadProjectBinding(repoDir string) (domain.ProjectBinding, bool) {
	cmd := exec.Command("git", "-C", repoDir, "rev-parse", "--path-format=absolute", "--git-common-dir")
	out, err := cmd.Output()
	if err != nil {
		return domain.ProjectBinding{}, false
	}
	commonDir := strings.TrimSpace(string(out))
	if commonDir == "" {
		return domain.ProjectBinding{}, false
	}
	raw, err := os.ReadFile(filepath.Join(commonDir, project.BindingFile))
	if err != nil {
		return domain.ProjectBinding{}, false
	}
	var binding domain.ProjectBinding
	if err := json.Unmarshal(raw, &binding); err != nil || !domain.ValidProjectID(binding.ProjectID) {
		return domain.ProjectBinding{}, false
	}
	return binding, true
}

// CreateTaskWorktree creates an isolated detached Git worktree for a worker task
// under parentDir (outside the source repo).
func CreateTaskWorktree(repoDir, parentDir, taskID string) (string, error) {
	if !taskIDPattern.MatchString(taskID) {
		return "", fmt.Errorf("invalid task id %q", taskID)
	}
	topOut, err := exec.Command("git", "-C", repoDir, "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return "", fmt.Errorf("task worktree requires a Git repository: %w", err)
	}
	repoRoot := strings.TrimSpace(string(topOut))
	if err := exec.Command("git", "-C", repoRoot, "rev-parse", "--verify", "HEAD^{commit}").Run(); err != nil {
		return "", errors.New("task worktree requires an existing Git commit")
	}
	wtPath := filepath.Join(parentDir, taskID)
	cmd := exec.Command("git", "-C", repoRoot, "worktree", "add", "--detach", wtPath, "HEAD")
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("create worktree for %s: %w (%s)", taskID, err, strings.TrimSpace(string(out)))
	}
	return wtPath, nil
}

// RemoveTaskWorktree removes a task's detached Git worktree.
func RemoveTaskWorktree(repoDir, wtPath string) {
	if wtPath == "" {
		return
	}
	_ = exec.Command("git", "-C", repoDir, "worktree", "remove", "--force", wtPath).Run()
	_ = os.RemoveAll(wtPath)
}
