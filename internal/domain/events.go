package domain

import "strconv"

// EventPage is the discussion-event portion of AW's handoff packet.
type EventPage struct {
	Thread    string            `json:"thread_id"`
	Watermark int64             `json:"watermark"`
	NextAfter int64             `json:"next_after"`
	More      bool              `json:"more_events"`
	Events    []DiscussionEvent `json:"events"`
}

const EventPageSize = 64

// DiscussionEvent contains identifiers only; it intentionally has no detail or text.
type DiscussionEvent struct {
	Seq      int64  `json:"seq"`
	Kind     string `json:"kind"`
	Revision int    `json:"revision,omitempty"`
	Run      int64  `json:"run_id,omitempty"`
}

func ParseEventCursor(s string) (int64, error) {
	if s == "" {
		return 0, Invalid
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, Invalid
		}
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0, Invalid
	}
	return n, nil
}
