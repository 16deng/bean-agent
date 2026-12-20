package main

import (
	"bytes"
	"context"
	"fmt"
	"time"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
)

// Deterministic fixture programs from the legacy ledger tests. They are kept
// local to the server test harness after internal/fixture was removed.
func legacyFixtureWorker(ctx context.Context, c client.Client, id int) (domain.Delivery, error) {
	p := fmt.Sprintf("/v1/runs/%d/", id)
	var work domain.Work
	var d domain.Delivery
	if e := c.Value(ctx, "POST", p+"claim", nil, &work); e != nil {
		return d, e
	}
	if work.Run != id || domain.Hash(work.Input) != work.InputHash {
		return d, domain.BadArtifact
	}
	if e := c.Value(ctx, "POST", p+"start", map[string]string{"sha256": work.InputHash}, &d); e != nil {
		return d, e
	}
	b, e := domain.EditHeading(work.Input, work.Spec.Title)
	if e != nil {
		return d, e
	}
	if e = c.Value(ctx, "POST", p+"complete", map[string][]byte{"candidate": b}, &d); e != nil {
		return d, e
	}
	e = c.Value(ctx, "POST", p+"publish", nil, &d)
	return d, e
}

func legacyFixtureMain(ctx context.Context, c client.Client, sel domain.Selection, onQueue func(domain.Delivery) error) (domain.Delivery, error) {
	var d domain.Delivery
	if e := c.Value(ctx, "POST", "/v1/runs", sel, &d); e != nil {
		return d, e
	}
	if e := onQueue(d); e != nil {
		return d, e
	}
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		var v domain.Inspection
		if e := c.Value(ctx, "GET", fmt.Sprintf("/v1/threads/ledger/deliveries/%d", d.Run), nil, &v); e != nil {
			return d, e
		}
		if v.WriteState == string(domain.Changed) || v.WriteState == string(domain.Pending) {
			return v.Delivery, domain.Fault(v.WriteState)
		}
		if v.WriteState == "written" {
			expected, e := domain.EditHeading(v.Input, v.Spec.Title)
			if e != nil || v.Run != d.Run || v.Revision != sel.Revision || v.Spec.Digest() != sel.Digest || domain.Hash(v.Input) != v.InputHash || v.ActualPath == "" || !bytes.Equal(expected, v.File) || domain.Hash(v.File) != v.OutputHash {
				return v.Delivery, domain.BadArtifact
			}
			e = c.Value(ctx, "POST", fmt.Sprintf("/v1/runs/%d/accept", d.Run), map[string]string{"sha256": v.OutputHash}, &d)
			return d, e
		}
		select {
		case <-ctx.Done():
			return d, ctx.Err()
		case <-tick.C:
		}
	}
}
