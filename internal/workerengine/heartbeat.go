package workerengine

import (
	"context"
	"time"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
)

// Leave room for the Device client's 10s request timeout within the control
// service's two-minute loss grace period.
const heartbeatInterval = 30 * time.Second

// RunExecuteWithHeartbeat keeps an already started execute attempt alive.
// Work must honor cancellation. Submit results only after this call succeeds.
func RunExecuteWithHeartbeat(ctx context.Context, device client.DeviceClient, projectID string, request domain.WorkflowStartRequest, work func(context.Context) error) error {
	return runWithHeartbeat(ctx, func(ctx context.Context) error {
		_, err := device.HeartbeatWorkflowExecute(ctx, projectID, request)
		return err
	}, work)
}

// RunReviewWithHeartbeat applies the same lifecycle to an exact review target.
func RunReviewWithHeartbeat(ctx context.Context, device client.DeviceClient, projectID string, request domain.WorkflowReviewStartRequest, work func(context.Context) error) error {
	return runWithHeartbeat(ctx, func(ctx context.Context) error {
		_, err := device.HeartbeatWorkflowReview(ctx, projectID, request)
		return err
	}, work)
}

func runWithHeartbeat(ctx context.Context, heartbeat, work func(context.Context) error) (err error) {
	if work == nil {
		return domain.Invalid
	}
	if cause := context.Cause(ctx); cause != nil {
		return cause
	}
	// Reconfirm ownership before any work, including on a replayed start.
	err = heartbeat(ctx)
	if cause := context.Cause(ctx); cause != nil {
		return cause
	}
	if err != nil {
		return err
	}

	task, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	report, stop := context.WithCancel(task)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(heartbeatInterval)
		defer ticker.Stop()
		for {
			select {
			case <-report.Done():
				return
			case <-ticker.C:
				if report.Err() != nil {
					return
				}
				if err := heartbeat(report); err != nil {
					// Stopping an in-flight HTTP request yields ErrNoReply.
					// A definitive refusal still wins over a racing work result.
					if report.Err() == nil || (err != client.ErrNoReply && err != context.Canceled) {
						cancel(err)
					}
					return
				}
			}
		}
	}()
	defer func() {
		stop()
		<-done
		if cause := context.Cause(task); cause != nil {
			err = cause
		}
	}()
	return work(task)
}
