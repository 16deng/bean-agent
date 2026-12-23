//go:build linux

package mux

import (
	"context"
	"fmt"
	"time"

	"github.com/16deng/bean-agent/internal/brain"
	"github.com/16deng/bean-agent/internal/domain"
)

// startBrainStartupSync pulls or pushes central memory once in the background
// at startup, so a machine switch picks up remote cards within seconds without
// blocking the native terminal from launching.
func (a *muxApp) startBrainStartupSync() {
	if a == nil || a.brainStore == nil || !domain.ValidProjectID(a.projectID) {
		return
	}
	a.mu.Lock()
	if a.brainSyncStarted {
		a.mu.Unlock()
		return
	}
	a.brainSyncStarted = true
	store := a.brainStore
	projectID := a.projectID
	a.mu.Unlock()
	control, ok := resolveControlClientFromProfile()
	if !ok {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		res, err := store.Sync(ctx, projectID, control, time.Now())
		if err != nil {
			return
		}
		if res.Status == brain.SyncStatusUpToDate && res.PendingAdded == 0 {
			return
		}
		a.mu.Lock()
		a.refreshBrainDrawerLocked()
		a.refreshPendingLocked()
		switch res.Status {
		case brain.SyncStatusPulled:
			a.statusMsg = fmt.Sprintf("brain synced from remote (revision %d)", res.Revision)
		case brain.SyncStatusConflict:
			if res.PendingAdded > 0 {
				a.statusMsg = fmt.Sprintf("brain conflict · %d item(s) in inbox (^G then i)", res.PendingAdded)
			}
		}
		a.mu.Unlock()
		a.triggerRedraw()
	}()
}
