package workerengine

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
)

func TestSubmitCompletionWithRetryRetriesOnlyHTTP(t *testing.T) {
	origDelay := writebackRetryDelay
	writebackRetryDelay = time.Millisecond
	t.Cleanup(func() { writebackRetryDelay = origDelay })

	modelRuns := 0
	httpCalls := 0
	receipt, err := submitCompletionWithRetry(t.Context(), func(context.Context) (domain.WorkflowCompletionReceipt, error) {
		httpCalls++
		if httpCalls < 3 {
			return domain.WorkflowCompletionReceipt{}, client.ErrNoReply
		}
		modelRuns++ // models the already-finished result being acknowledged, not executed.
		return domain.WorkflowCompletionReceipt{DeliveryID: "delivery-fixture"}, nil
	})
	if err != nil || receipt.DeliveryID != "delivery-fixture" || httpCalls != 3 || modelRuns != 1 {
		t.Fatalf("retry result receipt=%+v err=%v httpCalls=%d modelRuns=%d", receipt, err, httpCalls, modelRuns)
	}

	// Non-transport errors are never retried.
	calls := 0
	if _, err := submitCompletionWithRetry(t.Context(), func(context.Context) (domain.WorkflowCompletionReceipt, error) {
		calls++
		return domain.WorkflowCompletionReceipt{}, domain.Denied
	}); !errors.Is(err, domain.Denied) || calls != 1 {
		t.Fatalf("non-retryable error err=%v calls=%d", err, calls)
	}

	// Exhausted retries surface the last transport error.
	calls = 0
	if _, err := submitCompletionWithRetry(t.Context(), func(context.Context) (domain.WorkflowCompletionReceipt, error) {
		calls++
		return domain.WorkflowCompletionReceipt{}, client.ErrNoReply
	}); !errors.Is(err, client.ErrNoReply) || calls != writebackAttempts {
		t.Fatalf("exhausted retry err=%v calls=%d", err, calls)
	}

	// Cancellation stops waiting between attempts.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	calls = 0
	if _, err := submitCompletionWithRetry(ctx, func(context.Context) (domain.WorkflowCompletionReceipt, error) {
		calls++
		return domain.WorkflowCompletionReceipt{}, client.ErrNoReply
	}); !errors.Is(err, context.Canceled) || calls != 0 {
		t.Fatalf("cancelled retry err=%v calls=%d", err, calls)
	}
}
