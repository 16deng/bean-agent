package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/16deng/bean-agent/internal/store/postgres"
)

const (
	workflowLossGrace        = 2 * time.Minute
	workflowLossScanInterval = 15 * time.Second
	workflowLossScanTimeout  = 10 * time.Second
)

func runWorkflowLossMonitor(ctx context.Context, store *postgres.Store) {
	ticker := time.NewTicker(workflowLossScanInterval)
	defer ticker.Stop()
	for ctx.Err() == nil {
		scanCtx, cancel := context.WithTimeout(ctx, workflowLossScanTimeout)
		_, err := store.ScanWorkflowLoss(scanCtx, workflowLossGrace, postgres.MaxWorkflowLossScanBatch)
		cancel()
		if err != nil && ctx.Err() == nil {
			fmt.Fprintln(os.Stderr, "BeanAgent could not complete a workflow loss scan")
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
