package client

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/16deng/bean-agent/internal/domain"
)

func TestEvents(t *testing.T) {
	const after int64 = 5
	events := make([]domain.DiscussionEvent, domain.EventPageSize)
	for i := range events {
		events[i] = domain.DiscussionEvent{Seq: after + 2*int64(i+1), Kind: "comment"}
	}
	last := events[len(events)-1].Seq
	full := domain.EventPage{Thread: domain.Thread, Watermark: last + 1, NextAfter: last, More: true, Events: events}
	receipt := func(page domain.EventPage) string {
		t.Helper()
		b, err := json.Marshal(page)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	empty := `{"thread_id":"ledger","watermark":5,"next_after":5,"more_events":false,"events":[]}`
	terminal := `{"thread_id":"ledger","watermark":8,"next_after":8,"more_events":false,"events":[{"seq":8,"kind":"comment"}]}`
	for _, tc := range []struct {
		name      string
		body      string
		status    int
		wantCount int
		wantNext  int64
		wantMore  bool
	}{
		{"empty", empty, 200, 0, after, false},
		{"terminal with gap", terminal, 200, 1, 8, false},
		{"event has no kind", strings.Replace(terminal, `"comment"`, `""`, 1), 200, -1, 0, false},
		{"ambiguous event sequence", strings.Replace(terminal, `"seq":8`, `"seq":7,"seq":8`, 1), 200, -1, 0, false},
		{"unexpected event detail", strings.Replace(terminal, `"kind":"comment"`, `"kind":"comment","detail":"private"`, 1), 200, -1, 0, false},
		{"invalid optional run", strings.Replace(terminal, `"kind":"comment"`, `"kind":"comment","run_id":-1`, 1), 200, -1, 0, false},
		{"continued with gaps", receipt(full), 200, domain.EventPageSize, last, true},
		{"wrong status", empty, 202, -1, 0, false},
		{"wrong thread", strings.Replace(empty, `"ledger"`, `"other"`, 1), 200, -1, 0, false},
		{"extra field", `{"extra":true,` + empty[1:], 200, -1, 0, false},
		{"duplicate field", `{"next_after":5,` + empty[1:], 200, -1, 0, false},
		{"future input cursor", strings.Replace(empty, `"watermark":5`, `"watermark":4`, 1), 200, -1, 0, false},
		{"empty cursor jump", strings.Replace(empty, `"next_after":5`, `"next_after":6`, 1), 200, -1, 0, false},
		{"empty despite watermark", strings.Replace(empty, `"watermark":5,"next_after":5,"more_events":false`, `"watermark":6,"next_after":5,"more_events":true`, 1), 200, -1, 0, false},
		{"forged resume", strings.Replace(terminal, `"seq":8`, `"seq":7`, 1), 200, -1, 0, false},
		{"event beyond watermark", strings.Replace(terminal, `"watermark":8`, `"watermark":7`, 1), 200, -1, 0, false},
		{"event at input cursor", strings.Replace(terminal, `"seq":8`, `"seq":5`, 1), 200, -1, 0, false},
		{"out of order", strings.Replace(terminal, `[{`, `[{"seq":7,"kind":"comment"},{"seq":6,"kind":"comment"},{`, 1), 200, -1, 0, false},
		{"duplicate sequence", strings.Replace(terminal, `[{`, `[{"seq":8,"kind":"comment"},{`, 1), 200, -1, 0, false},
		{"wrong more flag", strings.Replace(receipt(full), `"more_events":true`, `"more_events":false`, 1), 200, -1, 0, false},
		{"null more flag", strings.Replace(empty, `false`, `null`, 1), 200, -1, 0, false},
		{"null events", strings.Replace(empty, `[]`, `null`, 1), 200, -1, 0, false},
		{"null entry", strings.Replace(terminal, `[{"seq":8,"kind":"comment"}]`, `[null]`, 1), 200, -1, 0, false},
		{"oversized page", receipt(domain.EventPage{Thread: domain.Thread, Watermark: last + 1, NextAfter: last + 1, Events: append(events, domain.DiscussionEvent{Seq: last + 1, Kind: "comment"})}), 200, -1, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.RequestURI() != "/v1/threads/ledger/events?after=5" || r.Header.Get("Authorization") != "Bearer test" {
					t.Errorf("unexpected request: %s %s or missing authorization", r.Method, r.URL.RequestURI())
				}
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			}))
			defer s.Close()
			c := Client{Addr: strings.TrimPrefix(s.URL, "http://"), Token: "test"}
			page, err := c.Events(t.Context(), after)
			if tc.wantCount < 0 {
				if err != invalidReply || page.Events != nil {
					t.Fatalf("expected invalid reply and no events, got %+v, %v", page, err)
				}
				return
			}
			if err != nil || page.Thread != domain.Thread || page.Events == nil || len(page.Events) != tc.wantCount || page.NextAfter != tc.wantNext || page.More != tc.wantMore {
				t.Fatalf("unexpected page: %+v, %v", page, err)
			}
		})
	}
}

func TestEventsRejectsNegativeCursor(t *testing.T) {
	if _, err := (Client{}).Events(t.Context(), -1); err != domain.Invalid {
		t.Fatalf("expected invalid request, got %v", err)
	}
}
