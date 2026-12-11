package main

import (
	"os"
	"slices"
	"testing"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/store/postgres"
	"github.com/jackc/pgx/v5"
)

func TestEventCursorUpgradeFrom001(t *testing.T) {
	dsn := database(t)
	ctx := t.Context()
	c, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(ctx)

	legacy, err := os.ReadFile("../../internal/store/postgres/001.sql")
	if err != nil {
		t.Fatal(err)
	}
	exec := func(sql string) {
		t.Helper()
		if _, err := c.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	exec(string(legacy))
	exec("CREATE TABLE bean_migrations (name text PRIMARY KEY); INSERT INTO bean_migrations VALUES ('001.sql')")

	const insertComment = "INSERT INTO bean_events (kind, actor, detail) VALUES ('comment', 'owner', $1)"
	insertLegacyComment := func(detail string) int64 {
		t.Helper()
		var id int64
		if err := c.QueryRow(ctx, insertComment+" RETURNING id", detail).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	rollbackComment := func() {
		t.Helper()
		tx, err := c.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if _, err := tx.Exec(ctx, insertComment, "not committed"); err != nil {
			t.Fatal(err)
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}

	const firstDetail = "original comment: 三月"
	const lastDetail = "second legacy comment\nwith another line"
	first := insertLegacyComment(firstDetail)
	rollbackComment()
	last := insertLegacyComment(lastDetail)
	if last != first+2 {
		t.Fatalf("expected one rolled-back identity between %d and %d", first, last)
	}

	open := func() *postgres.Store {
		t.Helper()
		db, err := postgres.Open(ctx, dsn)
		if err != nil {
			t.Fatal(err)
		}
		return db
	}
	assertPage := func(db *postgres.Store, after, end int64, want ...domain.DiscussionEvent) {
		t.Helper()
		page, err := db.Events(ctx, after)
		if err != nil {
			t.Fatal(err)
		}
		if page.Thread != "ledger" || page.Watermark != end || page.NextAfter != end || page.More || !slices.Equal(page.Events, want) {
			t.Fatalf("Events(%d) = %+v, want watermark and next cursor %d, events %+v", after, page, end, want)
		}
	}
	assertCursor := func(row pgx.Row, want int64) {
		t.Helper()
		var got int64
		if err := row.Scan(&got); err != nil || got != want {
			t.Fatalf("cursor = %d, err = %v; want %d", got, err, want)
		}
	}

	db := open()
	t.Cleanup(db.Close)
	assertPage(db, 0, last,
		domain.DiscussionEvent{Seq: first, Kind: "comment"},
		domain.DiscussionEvent{Seq: last, Kind: "comment"},
	)
	for _, legacyComment := range []struct {
		id     int64
		detail string
	}{{first, firstDetail}, {last, lastDetail}} {
		var detail string
		if err := c.QueryRow(ctx, "SELECT detail FROM bean_events WHERE id = $1", legacyComment.id).Scan(&detail); err != nil || detail != legacyComment.detail {
			t.Fatalf("legacy event %d detail = %q, err = %v; want %q", legacyComment.id, detail, err, legacyComment.detail)
		}
	}

	// A rollback now consumes an identity but must not consume a cursor.
	rollbackComment()
	assertCursor(c.QueryRow(ctx, insertComment+" RETURNING thread_seq", "new comment"), last+1)
	assertCursor(c.QueryRow(ctx, "INSERT INTO bean_events (kind, revision, run_id, actor) VALUES ('draft', NULL, NULL, 'main') RETURNING thread_seq"), last+2)
	assertPage(db, last, last+2,
		domain.DiscussionEvent{Seq: last + 1, Kind: "comment"},
		domain.DiscussionEvent{Seq: last + 2, Kind: "draft"},
	)
	db.Close()

	reopened := open()
	defer reopened.Close()
	assertPage(reopened, last+2, last+2)
	assertCursor(c.QueryRow(ctx, "INSERT INTO bean_events (kind, actor, detail, thread_seq) VALUES ('comment', 'owner', 'after reopen', -1) RETURNING thread_seq"), last+3)
	assertPage(reopened, last+2, last+3,
		domain.DiscussionEvent{Seq: last + 3, Kind: "comment"},
	)
}
