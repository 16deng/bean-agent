package client

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/16deng/bean-agent/internal/domain"
)

// Events reads a page of discussion events strictly after the supplied cursor.
func (c Client) Events(ctx context.Context, after int64) (domain.EventPage, error) {
	if after < 0 {
		return domain.EventPage{}, domain.Invalid
	}
	raw, err := c.call(ctx, http.MethodGet, fmt.Sprintf("/v1/threads/ledger/events?after=%d", after), nil, http.StatusOK)
	if err != nil {
		return domain.EventPage{}, err
	}

	// Use pointers to distinguish JSON null from valid zero values.
	var thread string
	var watermark, next *int64
	var more *bool
	var events []json.RawMessage
	if !exactFields(raw, map[string]any{
		"thread_id": &thread, "watermark": &watermark, "next_after": &next,
		"more_events": &more, "events": &events,
	}) || thread != domain.Thread || watermark == nil || next == nil || more == nil ||
		events == nil || len(events) > domain.EventPageSize || after > *watermark {
		return domain.EventPage{}, invalidReply
	}

	page := domain.EventPage{
		Thread: thread, Watermark: *watermark, NextAfter: *next, More: *more,
		Events: make([]domain.DiscussionEvent, 0, len(events)),
	}
	last := after
	for _, entry := range events {
		event, ok := discussionEvent(entry)
		if !ok || event.Seq <= last || event.Seq > page.Watermark {
			return domain.EventPage{}, invalidReply
		}
		last = event.Seq
		page.Events = append(page.Events, event)
	}
	if page.NextAfter != last || page.More != (last < page.Watermark) ||
		(page.More && len(events) != domain.EventPageSize) {
		return domain.EventPage{}, invalidReply
	}
	return page, nil
}

func discussionEvent(raw json.RawMessage) (domain.DiscussionEvent, bool) {
	var keys map[string]json.RawMessage
	var event domain.DiscussionEvent
	if json.Unmarshal(raw, &keys) != nil {
		return event, false
	}
	fields := map[string]any{"seq": &event.Seq, "kind": &event.Kind}
	_, hasRevision := keys["revision"]
	_, hasRun := keys["run_id"]
	if hasRevision {
		fields["revision"] = &event.Revision
	}
	if hasRun {
		fields["run_id"] = &event.Run
	}
	ok := exactFields(raw, fields) && event.Kind != "" &&
		(!hasRevision || event.Revision > 0) && (!hasRun || event.Run > 0)
	return event, ok
}
