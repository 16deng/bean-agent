package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"strconv"
	"testing"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
)

func TestDiscussionEventsCLIResumesAfterRestart(t *testing.T) {
	f := setup(t)
	prog, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	const body = "synthetic private comment; its text must never be in the event feed"
	putComment := func() {
		t.Helper()
		c := client.Client{Addr: f.addr, Token: f.main}
		if _, err := c.Call(t.Context(), "POST", "/v1/threads/ledger/comments", map[string]string{"body": body}); err != nil {
			t.Fatal(err)
		}
	}
	list := func(token string, args ...string) domain.EventPage {
		t.Helper()
		c := exec.CommandContext(t.Context(), prog, append([]string{"events"}, args...)...)
		c.Env = []string{"BEAN_TEST_CLI=1", "BEAN_ADDR=" + f.addr, "BEAN_TOKEN=" + token}
		raw, err := c.Output()
		if err != nil || bytes.Contains(raw, []byte(body)) {
			t.Fatalf("events failed or disclosed comment: %v", err)
		}
		var p domain.EventPage
		if err = json.Unmarshal(raw, &p); err != nil {
			t.Fatal(err)
		}
		return p
	}
	for range 65 {
		putComment()
	}
	first := list(f.main)
	if first.Thread != domain.Thread || len(first.Events) != 64 || first.Watermark != 65 || first.NextAfter != 64 || !first.More {
		t.Fatal(first)
	}
	f.stop()
	f.start()
	putComment()
	second := list(f.owner, strconv.FormatInt(first.NextAfter, 10))
	if len(second.Events) != 2 || second.Watermark != 66 || second.NextAfter != 66 || second.More {
		t.Fatal(second)
	}
	for i, ev := range append(first.Events, second.Events...) {
		if ev.Seq != int64(i+1) || ev.Kind != "comment" {
			t.Fatalf("missing or duplicate event at %d: %+v", i, ev)
		}
	}
	end := list(f.main, "66")
	if end.Events == nil || len(end.Events) != 0 || end.Watermark != 66 || end.NextAfter != 66 || end.More {
		t.Fatal(end)
	}
}
