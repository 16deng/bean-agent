package live

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/outbox"
)

// After the worker has stopped, preserve its recovery command even if the
// foreground turn returned before observing the worker error.
func (w *workerProgress) exitError(foreground error) error {
	if w.err == nil || errors.Is(foreground, w.err) {
		return foreground
	}
	return errors.Join(foreground, w.err)
}

func observeLost(parent context.Context, main client.Client, k outbox.Key, hash string, cause error) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), 5*time.Second)
	defer cancel()
	if err := main.RecordLoss(ctx, k.Run, k.Attempt, hash); err != nil {
		return fmt.Errorf("could not confirm worker state; inspect bean delivery %d and use bean lost %d %s after reconnecting: %w", k.Run, k.Run, k.Attempt, cause)
	}
	return fmt.Errorf("Run %d attempt %s needs_check: %w", k.Run, k.Attempt, cause)
}
