package live

import (
	"context"
	"fmt"
	"time"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/outbox"
)

func observeLost(parent context.Context, main client.Client, k outbox.Key, cause error) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), 5*time.Second)
	defer cancel()
	var d domain.Delivery
	path := fmt.Sprintf("/v1/runs/%d/attempts/%s/lost", k.Run, k.Attempt)
	err := main.Value(ctx, "PUT", path, nil, &d)
	if err != nil || d.Run != k.Run || d.Attempt != k.Attempt || d.RunState != "needs_check" {
		return fmt.Errorf("could not confirm worker state; inspect bean delivery %d and use bean lost %d %s after reconnecting: %w", k.Run, k.Run, k.Attempt, cause)
	}
	return fmt.Errorf("Run %d attempt %s needs_check: %w", k.Run, k.Attempt, cause)
}
