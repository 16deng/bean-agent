package main

import (
	"context"
	"io"

	"github.com/16deng/bean-agent/internal/workercli"
)

const workerOnceUsage = workercli.OnceUsage

func runWorkerOnce(ctx context.Context, args []string, out io.Writer) error {
	return workercli.RunOnce(ctx, args, out)
}

func runWorkerPTY(ctx context.Context, args []string, out io.Writer) error {
	return workercli.RunPTYOnce(ctx, args, out)
}
