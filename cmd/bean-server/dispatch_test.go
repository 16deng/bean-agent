//go:build linux || darwin

package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/coding"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

func TestKeyedCodingDispatch(t *testing.T) {
	f := codingProject(t)
	ctx := t.Context()
	c := client.Client{Addr: f.addr, Token: f.main}
	const prefix = "/v1/threads/ledger/run-requests/"
	const key = "march-ledger-fix"
	draft := f.call(f.main, "", "draft-code", "main")
	sel := domain.Selection{Revision: 1, Digest: draft["sha256"].(string)}
	if _, err := c.Call(ctx, "PUT", prefix+key, sel); err != domain.Unapproved {
		t.Fatal("unapproved dispatch", err)
	}
	f.call(f.owner, "", "approve", "1", sel.Digest)
	for _, bad := range []string{"x!", strings.Repeat("a", 97)} {
		if _, err := c.Call(ctx, "PUT", prefix+bad, sel); err != domain.Invalid {
			t.Fatal("invalid key", err)
		}
	}
	type reply struct {
		b   []byte
		err error
	}
	const callers = 12
	replies := make(chan reply, callers)
	start := make(chan struct{})
	for range callers {
		go func() {
			<-start
			b, e := c.Call(ctx, "PUT", prefix+key, sel)
			replies <- reply{b, e}
		}()
	}
	close(start)
	var first []byte
	for range callers {
		r := <-replies
		if r.err != nil || (first != nil && !bytes.Equal(first, r.b)) {
			t.Fatal("different enqueue receipt", string(r.b), r.err)
		}
		first = r.b
	}
	var d domain.Delivery
	if json.Unmarshal(first, &d) != nil || d.Run != 1 || d.Issue != 1 || d.RunState != "queued" || d.InputHash != domain.Hash(coding.Baseline) {
		t.Fatal("unexpected first receipt", string(first))
	}
	w := client.Client{Addr: f.addr, Token: f.worker}
	if _, e := w.Call(ctx, "POST", "/v1/runs/1/claim", nil); e != nil {
		t.Fatal(e)
	}
	f.call(f.main, "", "draft-code", "main")
	f.call(f.owner, "", "approve", "2", sel.Digest)
	put(t, f.root, coding.Path, "// local user edit\n")
	f.stop()
	f.start()
	c.Addr = f.addr
	again, e := c.Call(ctx, "PUT", prefix+key, sel)
	if e != nil || !bytes.Equal(first, again) {
		t.Fatal("after restart expected original queued receipt", string(again), e)
	}
	for _, other := range []domain.Selection{{Revision: 2, Digest: sel.Digest}, {Revision: 1, Digest: domain.Hash(nil)}} {
		if _, e := c.Call(ctx, "PUT", prefix+key, other); e != domain.KeyConflict {
			t.Fatal("changed payload", e)
		}
	}
	if _, e := (client.Client{Addr: f.addr, Token: f.owner}).Call(ctx, "PUT", prefix+key, sel); e != domain.Denied {
		t.Fatal("another actor replayed key", e)
	}
	db, e := pgx.Connect(ctx, f.dsn)
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close(ctx)
	var receipts, runs, issues, events int
	e = db.QueryRow(ctx, "SELECT (SELECT count(*) FROM bean_run_requests), (SELECT count(*) FROM bean_runs), (SELECT count(*) FROM bean_issues), (SELECT count(*) FROM bean_events WHERE kind='queued')").Scan(&receipts, &runs, &issues, &events)
	if e != nil || receipts != 1 || runs != 1 || issues != 1 || events != 1 {
		t.Fatal("duplicated or missing record", receipts, runs, issues, events, e)
	}
	fileIs(t, f.root, coding.Path, "// local user edit\n")
	t.Logf("coding input %s; %d concurrent calls; first=%sreplay=%sreceipts=%d issues=%d runs=%d queue events=%d", d.InputHash, callers, first, again, receipts, issues, runs, events)
}
