package outbox

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/coding"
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
	Receipt  domain.ResultReceipt `json:"receipt"`
	Delivery domain.Delivery      `json:"delivery"`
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
	err = c.Value(ctx, "POST", fmt.Sprintf("/v1/runs/%d/publish", k.Run), nil, &v.Delivery)
	if err != nil {
		return v, err
	}
	d := v.Delivery
	wantPath := fmt.Sprintf("bean-deliveries/run-%d/%s", k.Run, coding.Path)
	if d.Thread != domain.Thread || d.Issue < 1 || d.Run != p.Run || d.Attempt != p.Attempt || d.OutputHash != p.Hash ||
		d.RunState != "succeeded" || (d.IssueState != "awaiting_acceptance" && d.IssueState != "accepted") ||
		d.WriteState != "written" || d.ActualPath != wantPath {
		return v, domain.BadArtifact
	}
	return v, b.Confirm(p, v.Receipt)
}
