package main

import (
	"context"
	"fmt"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
)

func openDelivery(ctx context.Context, c client.Client, id int) (domain.Inspection, error) {
	var v domain.Inspection
	if err := c.Value(ctx, "GET", fmt.Sprintf("/v1/threads/ledger/deliveries/%d", id), nil, &v); err != nil {
		return domain.Inspection{}, err
	}
	if len(v.File) == 0 || domain.Hash(v.File) != v.OutputHash {
		return domain.Inspection{}, domain.Pending
	}
	return v, nil
}
