package workerengine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"slices"
	"strings"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/outbox"
	"github.com/16deng/bean-agent/internal/project"
	"github.com/16deng/bean-agent/internal/workspace"
)

// OnceOptions selects a single queued execute attempt. Revision and digest
// come from Device discovery, never from a second local plan.
type OnceOptions struct {
	URL, State, Repository string
	ProjectID, Role, RunID string
	Attempt                int
	CompletionKey          string
	Command                []string
	// PTY executes Command inside a reusable Headless PTY in a private
	// checkout instead of the Bubblewrap command adapter.
	PTY bool
	// WarmPool enables the optional single-slot warm session pool when the
	// runtime provides a decoupled driver; unsupported runtimes fall back cold.
	WarmPool bool
}

// RunOnce first reconciles this attempt's outbox under the paired state lock.
// It does not poll, resume an already running attempt or start a second run.
func RunOnce(ctx context.Context, o OnceOptions) (domain.WorkflowCompletionReceipt, error) {
	var zero domain.WorkflowCompletionReceipt
	suffix, ok := strings.CutPrefix(o.RunID, "run_")
	if !ok || !domain.ValidDigest(suffix) || !domain.ValidProjectID(o.ProjectID) || !domain.ValidRequestKey(o.Role) ||
		!domain.ValidRequestKey(o.CompletionKey) || o.Attempt < 1 || o.Attempt > math.MaxInt32 ||
		len(o.Command) == 0 || !filepath.IsAbs(o.Command[0]) || o.State == "" || slices.Contains(strings.Split(o.State, string(filepath.Separator)), "..") {
		return zero, domain.Invalid
	}
	state, err := filepath.Abs(o.State)
	if err != nil {
		return zero, err
	}
	unlock, err := lockWorkerState(state)
	if err != nil {
		return zero, err
	}
	defer unlock()
	session, err := LoadSession(state)
	if err != nil {
		return zero, err
	}
	device, err := client.NewDeviceClient(o.URL, session.Ticket)
	if err != nil {
		return zero, err
	}
	root, binding, err := project.ReadRepositoryBinding(ctx, o.Repository)
	if err != nil {
		return zero, fmt.Errorf("repository binding: %w", err)
	}
	real, err := filepath.EvalSymlinks(state)
	if err != nil || binding.ProjectID != o.ProjectID || o.URL != "http://"+binding.ControlAddr ||
		root == real || strings.HasPrefix(real, root+string(filepath.Separator)) {
		return zero, fmt.Errorf("repository or worker scope: %w", domain.Denied)
	}
	if o.WarmPool {
		pool := NewWarmPool(nil) // generic command harness has no decoupled driver
		defer pool.Close()
		_ = pool.Prewarm(ctx, WarmStartOptions{Harness: "command"})
	}
	box, err := outbox.Open(state)
	if err != nil {
		return zero, err
	}
	defer box.Close()
	key := outbox.WorkflowKey{ProjectID: o.ProjectID, RunID: o.RunID, Attempt: o.Attempt}
	pending, err := box.PendingExecute(key)
	if err != nil {
		return zero, fmt.Errorf("read completion: %w", err)
	}
	if pending == nil {
		completion, err := o.execute(ctx, device, session, root, state)
		if err != nil {
			return zero, err
		}
		if _, err := box.SaveWorkflowCompletion(completion); err != nil {
			return zero, fmt.Errorf("save completion before submission: %w", err)
		}
		pending, err = box.PendingExecute(key)
		if err != nil {
			return zero, fmt.Errorf("read saved completion: %w", err)
		}
		if pending == nil {
			return zero, domain.BadArtifact
		}
	}
	if pending.Key() != o.CompletionKey {
		return zero, domain.KeyConflict
	}
	receipt, err := submitCompletionWithRetry(ctx, func(ctx context.Context) (domain.WorkflowCompletionReceipt, error) {
		return pending.Resend(ctx, device)
	})
	if receipt.DeliveryID == "" {
		return zero, fmt.Errorf("completion unconfirmed; keep the outbox and retry with the same key: %w", err)
	}
	raw, marshalErr := json.Marshal(receipt)
	if marshalErr != nil || bytes.Contains(raw, []byte(session.Ticket)) || bytes.Contains(raw, []byte(session.Generation)) ||
		bytes.Contains(raw, []byte(domain.Hash([]byte(session.Ticket)))) {
		return zero, domain.BadArtifact
	}
	if !pending.ChecksPassed() {
		err = errors.Join(err, errors.New("completion recorded with failing checks"))
	}
	return receipt, err
}

func (o OnceOptions) execute(ctx context.Context, device client.DeviceClient, session domain.DeviceSession, root, stateDir string) (domain.WorkflowExecuteCompletion, error) {
	var completion domain.WorkflowExecuteCompletion
	brainStore := LoadWorkerBrainStore(root)
	runAttempt := func(ctx context.Context, exec func(context.Context, domain.WorkflowStartRequest, domain.WorkflowExecuteManifest, []domain.WorkflowUpstreamPatch, TaskBrief) (domain.WorkflowDeliveryEvidence, error)) error {
		scope := domain.WorkflowEligibleRunsRequest{Harness: "command", Role: o.Role, Kind: "execute", Limit: domain.MaxWorkflowEligibleRuns}
		runs, err := device.ListWorkflowEligibleRuns(ctx, o.ProjectID, scope)
		if err != nil {
			return fmt.Errorf("discover execute attempt: %w", err)
		}
		index := slices.IndexFunc(runs, func(r domain.WorkflowEligibleRun) bool { return r.RunID == o.RunID && r.Attempt == o.Attempt })
		if index < 0 {
			return fmt.Errorf("selected attempt is not eligible: %w", domain.WrongState)
		}
		run := runs[index]
		claim, err := device.ClaimWorkflowRun(ctx, o.ProjectID, domain.WorkflowClaimRequest{
			RunID: run.RunID, Revision: run.PlanRevision, Digest: run.PlanDigest, Harness: scope.Harness,
		})
		if err != nil {
			return fmt.Errorf("claim: %w", err)
		}
		if claim.Device != session.Device || claim.Generation != session.Generation || claim.IssueID != run.IssueID ||
			claim.IssueKey != run.IssueKey || claim.Attempt != run.Attempt {
			return domain.BadArtifact
		}
		request := domain.WorkflowStartRequest{RunID: run.RunID, Attempt: run.Attempt, Revision: run.PlanRevision,
			Digest: run.PlanDigest, Harness: scope.Harness, BaseCommit: claim.BaseCommit}
		started, err := device.StartWorkflowExecute(ctx, o.ProjectID, request)
		if err != nil {
			return fmt.Errorf("start: %w", err)
		}
		if started.IssueID != run.IssueID {
			return domain.BadArtifact
		}
		return RunExecuteWithHeartbeat(ctx, device, o.ProjectID, request, func(ctx context.Context) error {
			inputs, err := PrepareExecuteInputs(ctx, device, o.ProjectID, request)
			if err != nil {
				return fmt.Errorf("read execution inputs: %w", err)
			}
			m := inputs.Manifest
			if m.WorkflowStartReceipt != started || m.Role != o.Role || m.IssueKey != run.IssueKey ||
				!slices.Equal(m.WritePaths, claim.WritePaths) || !slices.Equal(m.UpstreamDeliveries, claim.UpstreamDeliveries) {
				return domain.BadArtifact
			}
			brief, err := PrepareTaskBrief(PrefetchOptions{
				Manifest: m, RepoDir: root, StateDir: stateDir,
				SessionID:  domain.WorkflowAttachSession(request.RunID, request.Attempt),
				BrainStore: brainStore,
			})
			if err != nil {
				return fmt.Errorf("prepare task brief: %w", err)
			}
			evidence, err := exec(ctx, request, m, inputs.UpstreamPatches, brief)
			if err != nil {
				return fmt.Errorf("execute: %w", err)
			}
			completion = domain.WorkflowExecuteCompletion{ProjectID: run.ProjectID, PlanRevision: run.PlanRevision,
				PlanDigest: run.PlanDigest, IssueID: run.IssueID, RunID: run.RunID, Attempt: run.Attempt,
				CompletionKey: o.CompletionKey, WorkflowDeliveryEvidence: evidence}
			return nil
		})
	}
	var runErr error
	if o.PTY {
		runErr = runAttempt(ctx, func(ctx context.Context, request domain.WorkflowStartRequest, m domain.WorkflowExecuteManifest, upstream []domain.WorkflowUpstreamPatch, brief TaskBrief) (domain.WorkflowDeliveryEvidence, error) {
			return runWorkflowPTY(ctx, device, o.ProjectID, request, root, stateDir, m, upstream, o.Command, brief.Env()...)
		})
	} else {
		runErr = workspace.WithWorkflowCommand(ctx, o.Command, func(command workspace.WorkflowCommand) error {
			return runAttempt(ctx, func(ctx context.Context, _ domain.WorkflowStartRequest, m domain.WorkflowExecuteManifest, upstream []domain.WorkflowUpstreamPatch, _ TaskBrief) (domain.WorkflowDeliveryEvidence, error) {
				return command.Execute(ctx, root, m, upstream)
			})
		})
	}
	return completion, runErr
}
