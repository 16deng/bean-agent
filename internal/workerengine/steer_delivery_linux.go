//go:build linux

package workerengine

import (
	"context"
	"strings"
	"time"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/mux"
)

const (
	steerPollInterval = 500 * time.Millisecond
	steerReportLimit  = 5 * time.Second
)

// runSteerDeliveryLoop polls queued steers for this execute attempt and
// injects them into the live headless PTY. Every write is preceded by a
// durable WAL intent and never repeated after a crash or uncertain write.
func runSteerDeliveryLoop(ctx context.Context, device client.DeviceClient, projectID string, request domain.WorkflowStartRequest, session *mux.HeadlessSession, stateDir string) {
	wal, err := openSteerWAL(stateDir)
	if err != nil {
		return
	}
	deliver := func() {
		if ctx.Err() != nil {
			return
		}
		callCtx, cancel := context.WithTimeout(ctx, steerReportLimit)
		defer cancel()
		steers, err := device.PendingRunSteers(callCtx, projectID, request)
		if err != nil {
			return
		}
		for _, steer := range steers {
			if ctx.Err() != nil {
				return
			}
			deliverRunSteer(ctx, device, projectID, request, session, wal, steer)
		}
	}
	deliver()
	ticker := time.NewTicker(steerPollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			deliver()
		}
	}
}

func steerPayload(text string) []byte {
	payload := []byte(text)
	if !strings.HasSuffix(text, "\n") && !strings.HasSuffix(text, "\r") {
		payload = append(payload, '\r')
	}
	return payload
}

func reportSteerState(ctx context.Context, device client.DeviceClient, projectID string, request domain.WorkflowStartRequest, steerID int64, state domain.SteerStateRequest) {
	reportCtx, cancel := context.WithTimeout(ctx, steerReportLimit)
	defer cancel()
	_, _ = device.ReportRunSteerState(reportCtx, projectID, request, steerID, state)
}

func sessionGone(session *mux.HeadlessSession) bool {
	if session == nil || session.Status().Exited {
		return true
	}
	select {
	case <-session.Done():
		return true
	default:
		return false
	}
}

func deliverRunSteer(ctx context.Context, device client.DeviceClient, projectID string, request domain.WorkflowStartRequest, session *mux.HeadlessSession, wal *steerWAL, steer domain.RunSteer) {
	if sessionGone(session) {
		return
	}
	if _, exists, err := wal.load(steer.RunID, steer.Attempt, steer.ID); err != nil {
		// An unreadable WAL cannot prove whether bytes were written.
		reportSteerState(ctx, device, projectID, request, steer.ID, domain.SteerStateRequest{Status: domain.SteerStatusDeliveryUnknown})
		return
	} else if exists {
		rec, _, err := wal.prepare(steer, time.Now().UTC())
		if err != nil {
			reportSteerState(ctx, device, projectID, request, steer.ID, domain.SteerStateRequest{Status: domain.SteerStatusDeliveryUnknown})
			return
		}
		reportSteerState(ctx, device, projectID, request, steer.ID, domain.SteerStateRequest{Status: rec.Status})
		return
	}

	// A fresh steer may only be injected while the terminal is safely writable.
	if session.Attached() {
		reportSteerState(ctx, device, projectID, request, steer.ID, domain.SteerStateRequest{
			Status: domain.SteerStatusFallbackQueued, FallbackReason: domain.SteerFallbackAttached,
		})
		return
	}
	status := session.Status()
	if sessionGone(session) {
		return
	}
	if status.State == mux.StateBlocked {
		reportSteerState(ctx, device, projectID, request, steer.ID, domain.SteerStateRequest{
			Status: domain.SteerStatusFallbackQueued, FallbackReason: domain.SteerFallbackAgentBlocked,
		})
		return
	}
	if status.Rows < 1 || status.Cols < 1 {
		reportSteerState(ctx, device, projectID, request, steer.ID, domain.SteerStateRequest{
			Status: domain.SteerStatusFallbackQueued, FallbackReason: domain.SteerFallbackUnsafe,
		})
		return
	}
	if ctx.Err() != nil {
		return
	}

	rec, shouldWrite, err := wal.prepare(steer, time.Now().UTC())
	if err != nil {
		reportSteerState(ctx, device, projectID, request, steer.ID, domain.SteerStateRequest{Status: domain.SteerStatusDeliveryUnknown})
		return
	}
	if !shouldWrite {
		reportSteerState(ctx, device, projectID, request, steer.ID, domain.SteerStateRequest{Status: rec.Status})
		return
	}
	if err := session.WriteInput(steerPayload(steer.Text)); err != nil {
		if _, cerr := wal.complete(steer, domain.SteerStatusDeliveryUnknown, time.Now().UTC()); cerr != nil {
			return
		}
		reportSteerState(ctx, device, projectID, request, steer.ID, domain.SteerStateRequest{Status: domain.SteerStatusDeliveryUnknown})
		return
	}
	if _, cerr := wal.complete(steer, domain.SteerStatusWrittenToPTY, time.Now().UTC()); cerr != nil {
		// Leave the durable intent untouched; a later tick reports it as unknown
		// instead of ever injecting the same bytes twice.
		return
	}
	reportSteerState(ctx, device, projectID, request, steer.ID, domain.SteerStateRequest{Status: domain.SteerStatusWrittenToPTY})
}
