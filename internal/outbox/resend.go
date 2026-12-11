package outbox

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
)

// Each trusted worker can select its own persistent state directory.
func OpenWorker() (*Box, error) {
	if dir := os.Getenv("BEAN_OUTBOX"); dir != "" {
		return Open(dir)
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return nil, err
	}
	return Open(filepath.Join(dir, "bean-agent", "outbox"))
}

type Returned struct {
	Receipt domain.ResultReceipt `json:"receipt"`
	Write   domain.WriteReceipt  `json:"writeback"`
}

func (b *Box) Resend(ctx context.Context, c client.Client, k Key) (Returned, error) {
	return b.ResendWithProgress(ctx, c, k, nil)
}

// ResendWithProgress reports verified receipts as each remote step completes.
// A replay can report the same receipt again.
func (b *Box) ResendWithProgress(ctx context.Context, c client.Client, k Key, progress func(Returned)) (Returned, error) {
	return b.resend(ctx, c, k, false, progress)
}

// WaitResend retries an incomplete reply while the selected pending bytes remain available.
func (b *Box) WaitResend(ctx context.Context, c client.Client, k Key) (Returned, error) {
	return b.resend(ctx, c, k, true, nil)
}

func (b *Box) resend(ctx context.Context, c client.Client, k Key, wait bool, progress func(Returned)) (Returned, error) {
	p, err := b.Load(k)
	if err != nil {
		return Returned{}, err
	}
	for {
		v, err := b.send(ctx, c, p, progress)
		if !wait || !errors.Is(err, client.ErrNoReply) {
			return v, err
		}
		select {
		case <-ctx.Done():
			return v, ctx.Err()
		case <-time.After(2 * time.Second):
		}
		current, err := b.Load(k)
		if err != nil {
			return v, err
		}
		if current.Hash != p.Hash {
			return v, domain.Changed
		}
	}
}

func (b *Box) send(ctx context.Context, c client.Client, p Pending, progress func(Returned)) (v Returned, err error) {
	v.Receipt, err = c.Report(ctx, p.Run, p.Attempt, p.Hash, p.Code)
	if err != nil {
		return v, err
	}
	if progress != nil {
		progress(v)
	}
	v.Write, err = c.PublishCode(ctx, p.Run, p.Attempt, p.Hash)
	if err != nil {
		return v, err
	}
	if progress != nil {
		progress(v)
	}
	return v, b.Confirm(p, v.Receipt)
}
