// Package workercli contains the command-line helpers shared by bean-worker
// and the legacy compatibility entrypoints.
package workercli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/mux"
	"github.com/16deng/bean-agent/internal/workerengine"
)

// OnceUsage documents the headless single-run worker invocation.
const OnceUsage = "bean-worker run-once --url URL --state DIRECTORY --repo ROOT --project PROJECT --harness command --role ROLE --run RUN --attempt N --completion-key KEY [--warm-pool=1] -- /absolute/command [args...]"

// PTYOnceUsage documents the headless PTY single-run worker invocation.
const PTYOnceUsage = "bean-worker run-pty --url URL --state DIRECTORY --repo ROOT --project PROJECT --harness command --role ROLE --run RUN --attempt N --completion-key KEY [--warm-pool=1] -- /absolute/command [args...]"

// AttachUsage documents attaching an interactive terminal to a worker PTY.
const AttachUsage = "bean-worker attach <session>"

// EligibleRunsUsage documents worker eligibility discovery.
const EligibleRunsUsage = "worker eligible-runs --url URL --state DIRECTORY --project PROJECT --harness HARNESS --role ROLE --kind execute|review"

// PairUsage documents pairing a worker identity into a new state directory.
const PairUsage = "worker pair --url URL --state NEW_DIRECTORY"

// RunOnce executes one headless worker run and writes its receipt on completion.
func RunOnce(ctx context.Context, args []string, out io.Writer) error {
	return runOnceMode(ctx, args, out, false, OnceUsage)
}

// RunPTYOnce executes one headless worker run inside a reusable Headless PTY.
func RunPTYOnce(ctx context.Context, args []string, out io.Writer) error {
	return runOnceMode(ctx, args, out, true, PTYOnceUsage)
}

type onceArgs struct {
	url, state, repo, project, role, runID, completionKey string
	attempt                                               int
	command                                               []string
	pty, warmPool                                         bool
}

func parseOnceArgs(args []string, pty bool, usage string) (onceArgs, error) {
	if len(args) < 20 || args[0] != "--url" || args[2] != "--state" || args[4] != "--repo" ||
		args[6] != "--project" || args[8] != "--harness" || args[9] != "command" || args[10] != "--role" ||
		args[12] != "--run" || args[14] != "--attempt" || args[16] != "--completion-key" {
		return onceArgs{}, errors.New(usage)
	}
	attempt, err := strconv.Atoi(args[15])
	if err != nil || strconv.Itoa(attempt) != args[15] || attempt < 1 {
		return onceArgs{}, errors.New(usage)
	}
	rest := args[18:]
	warmPool := false
	if len(rest) >= 1 && rest[0] == "--warm-pool=1" {
		warmPool = true
		rest = rest[1:]
	}
	if len(rest) < 2 || rest[0] != "--" || rest[1] == "" {
		return onceArgs{}, errors.New(usage)
	}
	return onceArgs{
		url: args[1], state: args[3], repo: args[5], project: args[7], role: args[11],
		runID: args[13], completionKey: args[17], attempt: attempt, command: rest[1:],
		pty: pty, warmPool: warmPool,
	}, nil
}

func runOnceMode(ctx context.Context, args []string, out io.Writer, pty bool, usage string) error {
	parsed, err := parseOnceArgs(args, pty, usage)
	if err != nil {
		return err
	}
	receipt, err := workerengine.RunOnce(ctx, workerengine.OnceOptions{
		URL: parsed.url, State: parsed.state, Repository: parsed.repo, ProjectID: parsed.project, Role: parsed.role,
		RunID: parsed.runID, Attempt: parsed.attempt, CompletionKey: parsed.completionKey,
		Command: parsed.command, PTY: parsed.pty, WarmPool: parsed.warmPool,
	})
	if receipt.DeliveryID != "" {
		if writeErr := json.NewEncoder(out).Encode(receipt); writeErr != nil {
			return errors.Join(err, errors.New("completion acknowledged but could not write receipt"))
		}
	}
	return err
}

// Attach connects the operator's terminal to a live worker headless PTY over
// its private Unix socket. Detaching never interrupts the remote session.
func Attach(ctx context.Context, args []string, in, out *os.File) error {
	_ = ctx
	if len(args) != 1 || args[0] == "" || args[0] == "-h" || args[0] == "--help" {
		if len(args) == 1 && (args[0] == "-h" || args[0] == "--help") {
			_, err := fmt.Fprintln(out, AttachUsage)
			return err
		}
		return errors.New(AttachUsage)
	}
	return mux.AttachWorkerSession(args[0], in, out)
}

// ListEligibleRuns queries the control plane for work this device may claim.
func ListEligibleRuns(ctx context.Context, args []string, out io.Writer) error {
	if len(args) != 12 || args[0] != "--url" || args[2] != "--state" || args[4] != "--project" ||
		args[6] != "--harness" || args[8] != "--role" || args[10] != "--kind" {
		return errors.New(EligibleRunsUsage)
	}
	request := domain.WorkflowEligibleRunsRequest{Harness: args[7], Role: args[9], Kind: args[11], Limit: domain.MaxWorkflowEligibleRuns}
	if !domain.ValidProjectID(args[5]) || request.Validate() != nil {
		return domain.Invalid
	}
	session, err := workerengine.LoadSession(args[3])
	if err != nil {
		return err
	}
	// A paired identity does not store an origin. Require the operator's explicit loopback URL.
	device, err := client.NewDeviceClient(args[1], session.Ticket)
	if err != nil {
		return err
	}
	runs, err := device.ListWorkflowEligibleRuns(ctx, args[5], request)
	if err != nil {
		return err
	}
	// An otherwise well-formed selector could echo a credential inside a prefixed ID.
	raw, err := json.Marshal(runs)
	if err != nil || bytes.Contains(raw, []byte(session.Ticket)) || bytes.Contains(raw, []byte(session.Generation)) ||
		bytes.Contains(raw, []byte(domain.Hash([]byte(session.Ticket)))) {
		return errors.New("invalid eligible Run selectors")
	}
	if _, err := out.Write(append(raw, '\n')); err != nil {
		return errors.New("could not write eligible Run selectors")
	}
	return nil
}

// Pair redeems a pairing envelope and atomically publishes a private worker state directory.
func Pair(ctx context.Context, args []string, in io.Reader, out io.Writer) error {
	if len(args) != 4 || args[0] != "--url" || args[2] != "--state" || args[3] == "" {
		return errors.New(PairUsage)
	}
	p, err := client.NewPairing(args[1])
	if err != nil {
		return err
	}
	raw, err := io.ReadAll(io.LimitReader(in, 1025))
	if err != nil || len(raw) > 1024 {
		return domain.Invalid
	}
	envelope, err := client.DecodePairing(raw)
	if err != nil {
		return err
	}
	state := workerengine.StateDir(args[3])
	// The operator must choose a trusted parent directory, not a shared or
	// attacker-writable location. Never remove anything recursively.
	// Split and append without cleaning away a symlink followed by "..".
	parentPath, _ := filepath.Split(state)
	if parentPath == "" {
		parentPath = "."
	}
	parent, err := os.Open(parentPath)
	if err != nil {
		return errors.New("cannot open worker state parent")
	}
	defer parent.Close()
	if os.Mkdir(state, 0700) != nil {
		return errors.New("cannot create new worker state directory")
	}
	var tmp string
	file := state + string(filepath.Separator) + workerengine.SessionFile
	linked, committed := false, false
	defer func() {
		if !committed {
			if tmp != "" {
				_ = os.Remove(tmp)
			}
			if linked {
				_ = os.Remove(file)
			}
			_ = os.Remove(state)
			_ = parent.Sync()
		}
	}()
	if os.Chmod(state, 0700) != nil {
		return errors.New("cannot secure worker state directory")
	}
	dir, err := os.Open(state)
	if err != nil {
		return errors.New("cannot open new worker state directory")
	}
	defer dir.Close()
	f, err := os.CreateTemp(state, ".worker-*")
	if err != nil {
		return errors.New("cannot prepare private worker state")
	}
	tmp = f.Name()
	defer f.Close()
	if f.Chmod(0600) != nil || dir.Sync() != nil || parent.Sync() != nil {
		return errors.New("cannot prepare durable private worker state")
	}
	s, err := p.Redeem(ctx, envelope)
	if err != nil {
		if err == domain.InvalidPairing {
			return err
		}
		return errors.New("pairing not confirmed; the owner must revoke the original device and generation before issuing a new code")
	}
	lost := errors.New("cannot save worker identity; the owner must revoke the original device and generation before issuing a new code")
	if json.NewEncoder(f).Encode(s) != nil || f.Sync() != nil || f.Close() != nil {
		return lost
	}
	// Link publishes the fully synced file atomically and cannot overwrite.
	if os.Link(tmp, file) != nil {
		return lost
	}
	linked = true
	if os.Remove(tmp) != nil {
		return lost
	}
	tmp = ""
	if dir.Sync() != nil {
		return lost
	}
	committed = true
	if json.NewEncoder(out).Encode(map[string]string{"device": s.Device, "thread_id": s.Thread, "path": file}) != nil {
		return errors.New("worker identity saved but could not write confirmation")
	}
	return nil
}
