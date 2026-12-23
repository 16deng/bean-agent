package client

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/16deng/bean-agent/internal/domain"
)

const maxInboxReply = 512 << 10

func decodeInboxItem(raw []byte, projectID string) (domain.InboxItem, error) {
	var item domain.InboxItem
	var snoozed *time.Time
	var resolved *time.Time
	if !utf8.Valid(raw) || !exactFields(raw, map[string]any{
		"id": &item.ID, "project_id": &item.ProjectID, "issue_id": &item.IssueID,
		"kind": &item.Kind, "dedupe_key": &item.DedupeKey, "title": &item.Title,
		"summary": &item.Summary, "status": &item.Status, "snoozed_until": &snoozed,
		"created_at": &item.CreatedAt, "updated_at": &item.UpdatedAt, "resolved_at": &resolved,
		"resolution_note": &item.ResolutionNote,
	}) || item.ProjectID != projectID {
		return domain.InboxItem{}, invalidReply
	}
	item.SnoozedUntil = snoozed
	item.ResolvedAt = resolved
	if item.Validate(projectID) != nil {
		return domain.InboxItem{}, invalidReply
	}
	return item, nil
}

func decodeInboxItems(raw []byte, projectID string) ([]domain.InboxItem, error) {
	var rawItems []json.RawMessage
	if !utf8.Valid(raw) || json.Unmarshal(raw, &rawItems) != nil || rawItems == nil || len(rawItems) > domain.MaxInboxListItems {
		return nil, invalidReply
	}
	items := make([]domain.InboxItem, len(rawItems))
	seen := make(map[int64]bool, len(rawItems))
	for i, rawItem := range rawItems {
		item, err := decodeInboxItem(rawItem, projectID)
		if err != nil || seen[item.ID] {
			return nil, invalidReply
		}
		seen[item.ID] = true
		items[i] = item
	}
	return items, nil
}

func inboxCall(ctx context.Context, c Client, method, path string, body any) (json.RawMessage, error) {
	raw, err := c.requestWithReplyLimit(ctx, method, path, body, http.StatusOK, "Bearer "+c.Token, true, nil, maxInboxReply)
	if err != nil {
		return nil, err
	}
	return raw, nil
}

// CreateInboxItem creates or reuses one active decision item.
func (c Client) CreateInboxItem(ctx context.Context, projectID string, req domain.InboxCreateRequest) (domain.InboxCreateResult, error) {
	if !domain.ValidProjectID(projectID) || req.Validate() != nil {
		return domain.InboxCreateResult{}, domain.Invalid
	}
	path := "/v2/projects/" + url.PathEscape(projectID) + "/inbox"
	raw, err := inboxCall(ctx, c, http.MethodPost, path, req)
	if err != nil {
		return domain.InboxCreateResult{}, err
	}
	var created bool
	var itemRaw json.RawMessage
	if !exactFields(raw, map[string]any{"created": &created, "item": &itemRaw}) || len(itemRaw) == 0 {
		return domain.InboxCreateResult{}, invalidReply
	}
	item, err := decodeInboxItem(itemRaw, projectID)
	if err != nil {
		return domain.InboxCreateResult{}, err
	}
	return domain.InboxCreateResult{Created: created, Item: item}, nil
}

// ListInboxItems returns active open/snoozed decision items for a project.
func (c Client) ListInboxItems(ctx context.Context, projectID string) ([]domain.InboxItem, error) {
	if !domain.ValidProjectID(projectID) {
		return nil, domain.Invalid
	}
	path := "/v2/projects/" + url.PathEscape(projectID) + "/inbox"
	raw, err := inboxCall(ctx, c, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	return decodeInboxItems(raw, projectID)
}

func inboxItemAction(ctx context.Context, c Client, projectID string, id int64, action string, body any) (domain.InboxItem, error) {
	if !domain.ValidProjectID(projectID) || id < 1 {
		return domain.InboxItem{}, domain.Invalid
	}
	path := "/v2/projects/" + url.PathEscape(projectID) + "/inbox/" + strconv.FormatInt(id, 10) + "/" + action
	raw, err := inboxCall(ctx, c, http.MethodPost, path, body)
	if err != nil {
		return domain.InboxItem{}, err
	}
	return decodeInboxItem(raw, projectID)
}

// SnoozeInboxItem silences one active item until the deadline.
func (c Client) SnoozeInboxItem(ctx context.Context, projectID string, id int64, until time.Time) (domain.InboxItem, error) {
	if until.IsZero() {
		return domain.InboxItem{}, domain.Invalid
	}
	return inboxItemAction(ctx, c, projectID, id, "snooze", domain.InboxSnoozeRequest{Until: until})
}

// ResolveInboxItem closes one active item with an optional note.
func (c Client) ResolveInboxItem(ctx context.Context, projectID string, id int64, note string) (domain.InboxItem, error) {
	if len(note) > 400 || !utf8.ValidString(note) {
		return domain.InboxItem{}, domain.Invalid
	}
	return inboxItemAction(ctx, c, projectID, id, "resolve", domain.InboxResolveRequest{Note: note})
}

// WakeInboxForIssue reopens snoozed items for one issue.
func (c Client) WakeInboxForIssue(ctx context.Context, projectID string, req domain.InboxWakeRequest) ([]domain.InboxItem, error) {
	if !domain.ValidProjectID(projectID) || req.Validate() != nil {
		return nil, domain.Invalid
	}
	path := "/v2/projects/" + url.PathEscape(projectID) + "/inbox/wake"
	raw, err := inboxCall(ctx, c, http.MethodPost, path, req)
	if err != nil {
		return nil, err
	}
	return decodeInboxItems(raw, projectID)
}
