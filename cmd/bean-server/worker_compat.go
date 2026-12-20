package main

import (
	"context"
	"io"

	"github.com/16deng/bean-agent/internal/workercli"
)

const workerOnceUsage = workercli.OnceUsage

// The legacy bean CLI exposed worker subcommands while tests still drive them
// in-process. The real implementation now lives in cmd/bean-worker.
func runWorkerOnce(ctx context.Context, args []string, out io.Writer) error {
	return workercli.RunOnce(ctx, args, out)
}

func listWorkerEligibleRuns(ctx context.Context, args []string, out io.Writer) error {
	return workercli.ListEligibleRuns(ctx, args, out)
}

func pairWorker(ctx context.Context, args []string, in io.Reader, out io.Writer) error {
	if len(args) > 0 && args[0] == "pair" {
		args = args[1:]
	}
	return workercli.Pair(ctx, args, in, out)
}
