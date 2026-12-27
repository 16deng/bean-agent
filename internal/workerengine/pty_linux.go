//go:build linux

package workerengine

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/mux"
	"github.com/16deng/bean-agent/internal/workspace"
)

// runWorkflowPTY runs the worker command as a native CLI inside a private
// checkout via the reusable mux Headless PTY, reporting layered agent status
// on change and returning bounded delivery evidence.
func runWorkflowPTY(ctx context.Context, device client.DeviceClient, projectID string, request domain.WorkflowStartRequest, root, stateDir string, m domain.WorkflowExecuteManifest, upstream []domain.WorkflowUpstreamPatch, argv []string, extraEnv ...string) (domain.WorkflowDeliveryEvidence, error) {
	if len(argv) == 0 || strings.TrimSpace(argv[0]) == "" {
		return domain.WorkflowDeliveryEvidence{}, domain.Invalid
	}
	return workspace.RunWorkflowEdits(ctx, root, m, upstream, func(ctx context.Context, checkout string) error {
		attach := domain.WorkflowAttachSession(request.RunID, request.Attempt)
		session, err := mux.StartHeadlessSession(mux.HeadlessSpec{
			ID: request.RunID, Name: attach, Role: "worker", Dir: checkout,
			Argv: argv, Env: append([]string(nil), extraEnv...), Rows: 24, Cols: 80, Attach: true,
		})
		if err != nil {
			return err
		}
		defer session.Close()
		reportCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		go reportPTYStatusLoop(reportCtx, device, projectID, request, session, attach)
		go runSteerDeliveryLoop(reportCtx, device, projectID, request, session, stateDir)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-session.Done():
			if code := session.ExitCode(); code != 0 {
				return fmt.Errorf("pty command exited with code %d", code)
			}
			reportPTYStatusOnce(ctx, device, projectID, request, session, attach)
			return nil
		}
	})
}

func reportPTYStatusLoop(ctx context.Context, device client.DeviceClient, projectID string, request domain.WorkflowStartRequest, session *mux.HeadlessSession, attach string) {
	ticker := time.NewTicker(DetectInterval)
	defer ticker.Stop()
	var last domain.WorkflowAgentStatus
	haveLast := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			status := headlessAgentStatus(session.Status(), attach)
			if haveLast && status == last {
				continue
			}
			if err := sendPTYStatus(ctx, device, projectID, request, status); err != nil {
				if ctx.Err() != nil {
					return
				}
				continue
			}
			last, haveLast = status, true
		}
	}
}

func reportPTYStatusOnce(ctx context.Context, device client.DeviceClient, projectID string, request domain.WorkflowStartRequest, session *mux.HeadlessSession, attach string) {
	status := headlessAgentStatus(session.Status(), attach)
	hbCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	_ = sendPTYStatus(hbCtx, device, projectID, request, status)
}

func sendPTYStatus(ctx context.Context, device client.DeviceClient, projectID string, request domain.WorkflowStartRequest, status domain.WorkflowAgentStatus) error {
	hbCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	_, err := device.HeartbeatWorkflowExecute(hbCtx, projectID, request.WithAgentStatus(status))
	return err
}

const DetectInterval = 100 * time.Millisecond

func headlessAgentStatus(st mux.HeadlessStatus, attach string) domain.WorkflowAgentStatus {
	state := string(st.State)
	if state == "" {
		state = "unknown"
	}
	source := string(st.Source)
	if source == "" {
		source = "none"
	}
	return domain.WorkflowAgentStatus{
		AgentState: state, StateSource: source, Summary: statusSummary(st.Summary),
		AttachSession: attach, Rows: st.Rows, Cols: st.Cols,
	}
}

func statusSummary(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	var b strings.Builder
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			b.WriteByte(' ')
		} else {
			b.WriteRune(r)
		}
	}
	out := strings.TrimSpace(b.String())
	if len(out) > 160 {
		cut := 160
		for cut > 0 && (out[cut]&0xC0) == 0x80 {
			cut--
		}
		out = out[:cut]
	}
	return out
}
