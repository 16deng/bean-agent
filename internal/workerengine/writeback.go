package workerengine

import (
	"context"
	"errors"
	"time"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
)

var writebackRetryDelay = 200 * time.Millisecond

const writebackAttempts = 3

// submitCompletionWithRetry only repeats the HTTP completion submission of an
// already-durable completion payload. It never re-enters command execution.
func submitCompletionWithRetry(ctx context.Context, submit func(context.Context) (domain.WorkflowCompletionReceipt, error)) (domain.WorkflowCompletionReceipt, error) {
	if submit == nil {
		return domain.WorkflowCompletionReceipt{}, domain.Invalid
	}
	var (
		receipt domain.WorkflowCompletionReceipt
		err     error
	)
	for attempt := 0; attempt < writebackAttempts; attempt++ {
		if cause := context.Cause(ctx); cause != nil {
			return receipt, cause
		}
		receipt, err = submit(ctx)
		if err == nil || receipt.DeliveryID != "" {
			return receipt, err
		}
		if !retryableWritebackError(err) || attempt == writebackAttempts-1 {
			return receipt, err
		}
		timer := time.NewTimer(writebackRetryDelay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return receipt, ctx.Err()
		case <-timer.C:
		}
	}
	return receipt, err
}

func retryableWritebackError(err error) bool {
	if err == nil {
		return false
	}
	// Only transport/HTTP-level delivery failures are retried; a valid receipt
	// mismatch or a policy denial needs operator attention, not another post.
	return errors.Is(err, client.ErrNoReply) || errors.Is(err, context.DeadlineExceeded)
}
