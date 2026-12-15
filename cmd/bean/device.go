package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/workerengine"
)

const deviceUsage = "devices pair DEVICE [TTL] | devices revoke DEVICE GENERATION | worker pair --url URL --state NEW_DIRECTORY | " + workerEligibleUsage
const workerEligibleUsage = "worker eligible-runs --url URL --state DIRECTORY --project PROJECT --harness HARNESS --role ROLE --kind execute|review"

func manageDevice(ctx context.Context, c client.Client, args []string, out io.Writer) error {
	if len(args) < 2 || !domain.ValidRequestKey(args[1]) {
		return errors.New(deviceUsage)
	}
	switch args[0] {
	case "pair":
		if len(args) > 3 {
			return errors.New(deviceUsage)
		}
		var ttl int
		if len(args) == 3 {
			var err error
			ttl, err = strconv.Atoi(args[2])
			if err != nil || strings.Trim(args[2], "0123456789") != "" || ttl < 0 || ttl > 300 {
				return domain.Invalid
			}
		}
		p, err := c.PairDevice(ctx, args[1], ttl)
		if err != nil {
			return err
		}
		if json.NewEncoder(out).Encode(p) != nil {
			return errors.New("could not deliver private pairing envelope; issue a replacement code")
		}
		return nil
	case "revoke":
		if len(args) != 3 {
			return errors.New(deviceUsage)
		}
		if err := c.RevokeDevice(ctx, args[1], args[2]); err != nil {
			return err
		}
		if json.NewEncoder(out).Encode(map[string]bool{"revoked": true}) != nil {
			return errors.New("device revoked but could not write confirmation")
		}
		return nil
	}
	return errors.New(deviceUsage)
}

func listWorkerEligibleRuns(ctx context.Context, args []string, out io.Writer) error {
	if len(args) != 12 || args[0] != "--url" || args[2] != "--state" || args[4] != "--project" ||
		args[6] != "--harness" || args[8] != "--role" || args[10] != "--kind" {
		return errors.New(workerEligibleUsage)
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

func pairWorker(ctx context.Context, args []string, in io.Reader, out io.Writer) error {
	if len(args) != 5 || args[0] != "pair" || args[1] != "--url" || args[3] != "--state" || args[4] == "" {
		return errors.New(deviceUsage)
	}
	p, err := client.NewPairing(args[2])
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
	state := workerengine.StateDir(args[4])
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
