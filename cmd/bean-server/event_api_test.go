//go:build linux || darwin

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/16deng/bean-agent/internal/domain"
)

func TestLedgerEventAPI(t *testing.T) {
	f := codingProject(t)
	sel, _ := codePlan(t, f)
	const path = "/v1/threads/ledger/events"
	c := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{}}
	t.Cleanup(c.CloseIdleConnections)
	get := func(token, target string, status int) []byte {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+f.addr+target, nil)
		if err != nil {
			t.Fatal(err)
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		res, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		raw, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatal(err)
		}
		if res.StatusCode != status {
			t.Fatalf("GET %s: got HTTP %d, want %d: %s", target, res.StatusCode, status, raw)
		}
		return raw
	}
	fault := func(token, target string, status int, want string) {
		t.Helper()
		raw := get(token, target, status)
		var reply map[string]string
		if err := json.Unmarshal(raw, &reply); err != nil || len(reply) != 1 || reply["error"] != want {
			t.Fatalf("GET %s: want error %q, got %s", target, want, raw)
		}
	}
	fault(f.worker, path, http.StatusForbidden, string(domain.Denied))
	fault("", path, http.StatusUnauthorized, "unauthenticated")
	get(f.owner, "/v1/threads/unknown/events", http.StatusNotFound)
	for _, query := range []string{"after", "after=", "after=-1", "after=+1", "after=%2B1", "after=1.0", "after=9223372036854775808", "after=%GG", "after=0&%61fter=0", "after=0&unknown=1", "unknown=0", "after=0;unknown=1", "after=0&"} {
		fault(f.main, path+"?"+query, http.StatusBadRequest, string(domain.Invalid))
	}

	raw := get(f.owner, path, http.StatusOK)
	if other := get(f.main, path+"?after=00", http.StatusOK); !bytes.Equal(raw, other) {
		t.Fatalf("owner and main received different initial pages: %s versus %s", raw, other)
	}
	var page domain.EventPage
	if err := json.Unmarshal(raw, &page); err != nil {
		t.Fatal(err)
	}
	if page.Thread != domain.Thread || len(page.Events) == 0 || page.More || page.NextAfter != page.Watermark {
		t.Fatalf("unexpected initial page: %s", raw)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || len(fields) != 5 {
		t.Fatalf("unexpected page fields: %s", raw)
	}
	for _, key := range []string{"thread_id", "watermark", "next_after", "more_events", "events"} {
		if _, ok := fields[key]; !ok {
			t.Fatalf("missing page field %q: %s", key, raw)
		}
	}
	var rows []map[string]json.RawMessage
	if err := json.Unmarshal(fields["events"], &rows); err != nil {
		t.Fatal(err)
	}
	matched := false
	var previous int64
	for i, row := range rows {
		for key := range row {
			switch key {
			case "seq", "kind", "revision", "run_id":
			default:
				t.Fatalf("unexpected event field %q: %s", key, fields["events"])
			}
		}
		event := page.Events[i]
		if event.Seq <= previous || event.Kind == "" {
			t.Fatalf("invalid event order or metadata: %+v", event)
		}
		previous = event.Seq
		matched = matched || event.Revision == sel.Revision
	}
	if !matched || previous != page.NextAfter {
		t.Fatalf("page did not identify revision %d or cursor did not match the last event: %s", sel.Revision, raw)
	}
	private, err := os.ReadFile(filepath.Join(f.root, "private/unselected.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, hidden := range []string{f.owner, f.main, f.worker, sel.Digest, "private/unselected.md", string(private)} {
		if bytes.Contains(raw, []byte(hidden)) {
			t.Fatal("event JSON exposed hidden material")
		}
	}

	tail := get(f.main, fmt.Sprintf("%s?after=%d", path, page.NextAfter), http.StatusOK)
	var empty domain.EventPage
	if err := json.Unmarshal(tail, &empty); err != nil || empty.Thread != domain.Thread || empty.Events == nil || len(empty.Events) != 0 || empty.More || empty.NextAfter != page.NextAfter || empty.Watermark != page.Watermark {
		t.Fatalf("unexpected page at watermark: %s", tail)
	}
	fault(f.main, fmt.Sprintf("%s?after=%d", path, page.Watermark+1), http.StatusBadRequest, string(domain.Invalid))
}
