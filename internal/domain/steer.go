package domain

import (
	"strings"
	"time"
	"unicode/utf8"
)

const (
	MaxSteerTextBytes      = 2000
	MaxRunSteersPerAttempt = 10
	MaxRunSteerList        = 100

	SteerStatusQueued          = "queued"
	SteerStatusFallbackQueued  = "fallback_queued"
	SteerStatusWrittenToPTY    = "written_to_pty"
	SteerStatusDeliveryUnknown = "delivery_unknown"

	SteerFallbackRunEnded     = "run_ended"
	SteerFallbackLimitReached = "limit_reached"
	SteerFallbackAgentBlocked = "agent_blocked"
	SteerFallbackAttached     = "worker_attached"
	SteerFallbackUnsafe       = "unsafe_terminal"
)

// RunSteer is one bounded mid-run steering message for an execute attempt.
type RunSteer struct {
	ID             int64      `json:"id"`
	ProjectID      string     `json:"project_id"`
	RunID          string     `json:"run_id"`
	Attempt        int        `json:"attempt"`
	IssueID        string     `json:"issue_id"`
	Actor          string     `json:"actor"`
	Text           string     `json:"text"`
	Status         string     `json:"status"`
	FallbackReason string     `json:"fallback_reason"`
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
	DeliveredAt    *time.Time `json:"delivered_at"`
}

func validSteerText(text string) bool {
	if !utf8.ValidString(text) || len(text) > MaxSteerTextBytes || strings.TrimSpace(text) == "" {
		return false
	}
	for _, r := range text {
		if r == 0 || (r < 0x20 && r != '\n' && r != '\r' && r != '\t') || r == 0x7f {
			return false
		}
	}
	return true
}

func validSteerFallbackReason(reason string) bool {
	switch reason {
	case SteerFallbackRunEnded, SteerFallbackLimitReached, SteerFallbackAgentBlocked,
		SteerFallbackAttached, SteerFallbackUnsafe:
		return true
	}
	return false
}

func validSteerStatus(status string) bool {
	switch status {
	case SteerStatusQueued, SteerStatusFallbackQueued, SteerStatusWrittenToPTY, SteerStatusDeliveryUnknown:
		return true
	}
	return false
}

// Validate checks bounds, status/fallback pairing and timestamp invariants.
func (s RunSteer) Validate(projectID string) error {
	if !ValidProjectID(projectID) || s.ProjectID != projectID || s.ID < 1 ||
		!validWorkflowClaimID(s.RunID, "run_") || s.Attempt < 1 || s.Attempt > 2147483647 ||
		!ValidRequestKey(s.IssueID) || (s.Actor != "owner" && s.Actor != "main") ||
		!validSteerText(s.Text) || !validSteerStatus(s.Status) ||
		s.CreatedAt.IsZero() || s.UpdatedAt.IsZero() {
		return Invalid
	}
	switch s.Status {
	case SteerStatusFallbackQueued:
		if !validSteerFallbackReason(s.FallbackReason) || s.DeliveredAt != nil {
			return Invalid
		}
	default:
		if s.FallbackReason != "" {
			return Invalid
		}
	}
	if (s.Status == SteerStatusWrittenToPTY) != (s.DeliveredAt != nil) {
		return Invalid
	}
	if s.DeliveredAt != nil && s.DeliveredAt.IsZero() {
		return Invalid
	}
	return nil
}

// SteerCreateRequest is the strict payload for an owner/main steer.
type SteerCreateRequest struct {
	Text string `json:"text"`
}

func (r SteerCreateRequest) Validate() error {
	if !validSteerText(r.Text) {
		return Invalid
	}
	return nil
}

// SteerStateRequest is the worker's honest delivery state report.
type SteerStateRequest struct {
	Status         string `json:"status"`
	FallbackReason string `json:"fallback_reason,omitempty"`
}

func (r SteerStateRequest) Validate() error {
	switch r.Status {
	case SteerStatusWrittenToPTY, SteerStatusDeliveryUnknown:
		if r.FallbackReason != "" {
			return Invalid
		}
		return nil
	case SteerStatusFallbackQueued:
		switch r.FallbackReason {
		case SteerFallbackAgentBlocked, SteerFallbackAttached, SteerFallbackUnsafe, SteerFallbackRunEnded:
			return nil
		}
	}
	return Invalid
}
