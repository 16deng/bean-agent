//go:build linux

package mux

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"os"
	"time"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/profile"
)

// resolveControlClientFromProfile mirrors the lightweight client wiring used
// by `bean ctl` so the mux daemon can aggregate remote worker statuses.
func resolveControlClientFromProfile() (client.Client, bool) {
	path, err := profile.DefaultPath()
	if err != nil {
		return client.Client{}, false
	}
	p, err := profile.Load(path)
	if err != nil {
		return client.Client{}, false
	}
	addr := os.Getenv("BEAN_ADDR")
	if addr == "" && p.ServerURL != "" {
		u, parseErr := url.Parse(p.ServerURL)
		if parseErr != nil || u.Host == "" {
			return client.Client{}, false
		}
		addr = u.Host
	}
	if addr == "" {
		addr = "127.0.0.1:8389"
	}
	if _, _, splitErr := net.SplitHostPort(addr); splitErr != nil {
		return client.Client{}, false
	}
	token := os.Getenv("BEAN_TOKEN")
	if token == "" {
		token = p.Token
	}
	if token == "" {
		return client.Client{}, false
	}
	return client.Client{Addr: addr, Token: token}, true
}

// startRemoteStatusPolling refreshes remote worker statuses at a low rate so
// the sidebar can surface blocked sessions without blocking rendering.
func (a *muxApp) startRemoteStatusPolling() {
	a.mu.Lock()
	if a.remoteStop != nil || !domain.ValidProjectID(a.projectID) {
		a.mu.Unlock()
		return
	}
	control, ok := resolveControlClientFromProfile()
	if !ok {
		a.mu.Unlock()
		return
	}
	stop := make(chan struct{})
	a.remoteStop = stop
	projectID := a.projectID
	a.mu.Unlock()

	go func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
			statuses, err := control.ListWorkflowRunStatuses(ctx, projectID)
			cancel()
			if err == nil {
				a.applyRemoteStatuses(statuses)
			}
			select {
			case <-stop:
				return
			case <-ticker.C:
			}
		}
	}()
}

func (a *muxApp) applyRemoteStatuses(statuses []domain.WorkflowRunStatusView) {
	a.mu.Lock()
	seen := make(map[string]string, len(statuses))
	newlyBlocked := false
	for _, st := range statuses {
		seen[st.RunID] = st.AgentState
		if st.AgentState == "blocked" && a.remoteSeen[st.RunID] != "blocked" {
			newlyBlocked = true
		}
	}
	changed := len(statuses) != len(a.remoteStatuses) || newlyBlocked
	if !changed {
		for i, st := range statuses {
			if a.remoteStatuses[i].RunID != st.RunID || a.remoteStatuses[i].AgentState != st.AgentState ||
				a.remoteStatuses[i].AttachSession != st.AttachSession || a.remoteStatuses[i].Device != st.Device ||
				a.remoteStatuses[i].UpdatedAt != st.UpdatedAt {
				changed = true
				break
			}
		}
	}
	a.remoteStatuses = append([]domain.WorkflowRunStatusView(nil), statuses...)
	a.remoteSeen = seen
	if newlyBlocked {
		a.remoteBell = true
		a.statusMsg = "remote worker blocked · open sidebar (^G) then press t for SSH attach"
	}
	a.mu.Unlock()
	if changed || newlyBlocked {
		a.triggerRedraw()
	}
}

// requestRemoteTakeoverLocked queues one SSH takeover for the newest blocked
// remote worker with an attach session and a configured ssh target.
func (a *muxApp) requestRemoteTakeoverLocked() {
	for _, st := range a.remoteStatuses {
		if st.AgentState != "blocked" || st.AttachSession == "" {
			continue
		}
		target, found := (profile.Profile{SSHTargets: a.sshTargets}).SSHTargetFor(st.Device)
		if !found {
			a.statusMsg = fmt.Sprintf("no ssh_targets entry for worker %q (add ~/.bean/profile.json ssh_targets)", st.Device)
			return
		}
		req := SSHAttachRequest{Host: target, Session: st.AttachSession}
		if !req.Validate() {
			a.statusMsg = "invalid ssh target or attach session"
			return
		}
		a.pendingSSH = &req
		a.statusMsg = "SSH attach: " + target + " → " + st.AttachSession
		return
	}
	a.statusMsg = "no remote blocked worker with an attach session"
}

func (a *muxApp) takePendingSSH() *SSHAttachRequest {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.pendingSSH == nil {
		return nil
	}
	req := *a.pendingSSH
	a.pendingSSH = nil
	return &req
}
