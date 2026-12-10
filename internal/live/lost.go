package live

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/outbox"
)

type backgroundWorker struct {
	wg  sync.WaitGroup
	err error
}

// Preserve the operator's recovery command even when a foreground turn (or
// terminal EOF) returns before it consumes the background result channel.
func (b *backgroundWorker) finish(cancel context.CancelFunc, foreground error) error {
	cancel()
	b.wg.Wait()
	if b.err == nil || errors.Is(foreground, b.err) {
		return foreground
	}
	return errors.Join(foreground, b.err)
}

func observeLost(parent context.Context, main client.Client, k outbox.Key, hash string, cause error) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), 5*time.Second)
	defer cancel()
	if err := main.RecordLoss(ctx, k.Run, k.Attempt, hash); err != nil {
		return fmt.Errorf("could not confirm worker state; inspect bean delivery %d and use bean lost %d %s after reconnecting: %w", k.Run, k.Run, k.Attempt, cause)
	}
	return fmt.Errorf("Run %d attempt %s needs_check: %w", k.Run, k.Attempt, cause)
}
