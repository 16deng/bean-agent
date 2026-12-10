package outbox

import (
	"context"
	"os"
	"path/filepath"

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

func (b *Box) Resend(ctx context.Context, c client.Client, k Key) (v Returned, err error) {
	p, err := b.Load(k)
	if err != nil {
		return v, err
	}
	v.Receipt, err = c.Report(ctx, k.Run, k.Attempt, p.Hash, p.Code)
	if err != nil {
		return v, err
	}
	v.Write, err = c.PublishCode(ctx, k.Run, k.Attempt, p.Hash)
	if err != nil {
		return v, err
	}
	return v, b.Confirm(p, v.Receipt)
}
