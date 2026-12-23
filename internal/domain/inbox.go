package domain

import (
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

// Bounded decision Inbox contract: only six human-decision event kinds are
// accepted; routine progress never enters the Inbox.
const (
	InboxKindApprovalRequired = "approval_required"
	InboxKindAgentBlocked     = "agent_blocked"
	InboxKindAwaitingAccept   = "awaiting_accept"
	InboxKindReviewFailed     = "review_failed"
	InboxKindRunFailed        = "run_failed"
	InboxKindPRAttention      = "pr_attention"

	InboxStatusOpen     = "open"
	InboxStatusSnoozed  = "snoozed"
	InboxStatusResolved = "resolved"

	MaxInboxTitleBytes   = 200
	MaxInboxSummaryBytes = 1000
	MaxInboxDedupeBytes  = 200
	MaxInboxListItems    = 100
	MaxInboxSnoozeWindow = 31 * 24 * time.Hour
)

var inboxDedupePattern = regexp.MustCompile(`^[A-Za-z0-9:._-]{1,200}$`)

// ValidInboxKind enforces the six-kind whitelist.
func ValidInboxKind(kind string) bool {
	switch kind {
	case InboxKindApprovalRequired, InboxKindAgentBlocked, InboxKindAwaitingAccept,
		InboxKindReviewFailed, InboxKindRunFailed, InboxKindPRAttention:
		return true
	}
	return false
}

// ValidInboxStatus reports whether status is a stored Inbox status.
func ValidInboxStatus(status string) bool {
	return status == InboxStatusOpen || status == InboxStatusSnoozed || status == InboxStatusResolved
}

func validInboxText(value string, max int) bool {
	return utf8.ValidString(value) && len(value) <= max &&
		!strings.ContainsFunc(value, func(r rune) bool { return r < 0x20 || r == 0x7f })
}

// InboxItem is one stored human-decision item.
type InboxItem struct {
	ID             int64      `json:"id"`
	ProjectID      string     `json:"project_id"`
	IssueID        string     `json:"issue_id"`
	Kind           string     `json:"kind"`
	DedupeKey      string     `json:"dedupe_key"`
	Title          string     `json:"title"`
	Summary        string     `json:"summary"`
	Status         string     `json:"status"`
	SnoozedUntil   *time.Time `json:"snoozed_until"`
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
	ResolvedAt     *time.Time `json:"resolved_at"`
	ResolutionNote string     `json:"resolution_note"`
}

// Validate checks one stored item against its project and whitelist bounds.
func (i InboxItem) Validate(projectID string) error {
	if !ValidProjectID(projectID) || i.ProjectID != projectID || i.ID < 1 || !ValidRequestKey(i.IssueID) ||
		!ValidInboxKind(i.Kind) || !inboxDedupePattern.MatchString(i.DedupeKey) ||
		!validInboxText(i.Title, MaxInboxTitleBytes) || strings.TrimSpace(i.Title) == "" ||
		!validInboxText(i.Summary, MaxInboxSummaryBytes) || !ValidInboxStatus(i.Status) ||
		!validInboxText(i.ResolutionNote, 400) ||
		i.CreatedAt.IsZero() || i.UpdatedAt.IsZero() {
		return Invalid
	}
	switch i.Status {
	case InboxStatusSnoozed:
		if i.SnoozedUntil == nil || i.SnoozedUntil.IsZero() || i.ResolvedAt != nil || i.ResolutionNote != "" {
			return Invalid
		}
	case InboxStatusOpen:
		if i.SnoozedUntil != nil || i.ResolvedAt != nil || i.ResolutionNote != "" {
			return Invalid
		}
	case InboxStatusResolved:
		if i.SnoozedUntil != nil || i.ResolvedAt == nil || i.ResolvedAt.IsZero() {
			return Invalid
		}
	}
	return nil
}

// InboxCreateRequest is the strict payload for creating a decision item.
type InboxCreateRequest struct {
	IssueID   string `json:"issue_id"`
	Kind      string `json:"kind"`
	DedupeKey string `json:"dedupe_key"`
	Title     string `json:"title"`
	Summary   string `json:"summary,omitempty"`
}

func (r InboxCreateRequest) Validate() error {
	if !ValidRequestKey(r.IssueID) || !ValidInboxKind(r.Kind) || !inboxDedupePattern.MatchString(r.DedupeKey) ||
		!validInboxText(r.Title, MaxInboxTitleBytes) || strings.TrimSpace(r.Title) == "" ||
		!validInboxText(r.Summary, MaxInboxSummaryBytes) {
		return Invalid
	}
	return nil
}

// InboxSnoozeRequest snoozes one item until the bounded deadline.
type InboxSnoozeRequest struct {
	Until time.Time `json:"until"`
}

func (r InboxSnoozeRequest) Validate(now time.Time) error {
	if r.Until.IsZero() || !r.Until.After(now) || r.Until.After(now.Add(MaxInboxSnoozeWindow)) {
		return Invalid
	}
	return nil
}

// InboxWakeRequest wakes snoozed items for one issue after a qualifying event.
type InboxWakeRequest struct {
	IssueID string `json:"issue_id"`
	Reason  string `json:"reason"`
}

func (r InboxWakeRequest) Validate() error {
	if !ValidRequestKey(r.IssueID) {
		return Invalid
	}
	switch r.Reason {
	case "run_failed", "mention", "reassigned", "upstream_completed":
		return nil
	}
	return Invalid
}

// InboxResolveRequest accepts the resolution actor note without changing scope.
type InboxResolveRequest struct {
	Note string `json:"note,omitempty"`
}

func (r InboxResolveRequest) Validate() error {
	if !validInboxText(r.Note, 400) {
		return Invalid
	}
	return nil
}

// InboxCreateResult reports whether Create inserted a new item or deduped to
// an existing active one.
type InboxCreateResult struct {
	Created bool      `json:"created"`
	Item    InboxItem `json:"item"`
}
