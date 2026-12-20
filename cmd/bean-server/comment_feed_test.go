package main

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

func TestCommentFeed(t *testing.T) {
	const path = "/v1/threads/ledger/comments"
	const marker = "COMMENT-FEED-FIXTURE"
	f := setup(t)
	ctx := t.Context()
	conn, err := pgx.Connect(ctx, f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	get := func(token string) domain.CommentFeed {
		t.Helper()
		var feed domain.CommentFeed
		c := client.Client{Addr: f.addr, Token: token}
		if err := c.Value(ctx, "GET", path, nil, &feed); err != nil {
			t.Fatal(err)
		}
		return feed
	}
	if got := get(f.owner); got.Thread != domain.Thread || got.Comments == nil || len(got.Comments) != 0 {
		t.Fatalf("empty feed: %#v", got)
	}
	insert := func(kind, actor, body string) int64 {
		t.Helper()
		var id int64
		if err := conn.QueryRow(ctx, `INSERT INTO bean_events(kind,actor,detail) VALUES($1,$2,$3) RETURNING id`, kind, actor, body).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	old := domain.CommentEntry{Actor: "main", Body: marker + " historical\n@worker"}
	old.ID = insert("comment", old.Actor, old.Body)
	if got := get(f.main); !reflect.DeepEqual(got.Comments, []domain.CommentEntry{old}) {
		t.Fatalf("existing comment: %#v", got)
	}

	entries := []domain.CommentEntry{old}
	for i := range 52 {
		actor, token := "owner", f.owner
		if i%2 != 0 {
			actor, token = "main", f.main
		}
		body := fmt.Sprintf("%s %02d\n第二行 @worker\n", marker, i)
		c := client.Client{Addr: f.addr, Token: token}
		var receipt map[string]string
		if err := c.Value(ctx, "POST", path, map[string]string{"body": body}, &receipt); err != nil {
			t.Fatal(err)
		}
		if len(receipt) != 1 || receipt["kind"] != "comment" {
			t.Fatalf("POST receipt changed: %v", receipt)
		}
		var id int64
		if err := conn.QueryRow(ctx, `SELECT id FROM bean_events WHERE kind='comment' AND detail=$1`, body).Scan(&id); err != nil {
			t.Fatal(err)
		}
		entries = append(entries, domain.CommentEntry{ID: id, Actor: actor, Body: body})
		if i == 25 || i == 51 {
			insert("drafted", "main", "NONCOMMENT-FIXTURE")
		}
	}
	want := domain.CommentFeed{Thread: domain.Thread, Comments: make([]domain.CommentEntry, 50)}
	for i := range want.Comments {
		want.Comments[i] = entries[len(entries)-1-i]
	}
	check := func(token string) {
		t.Helper()
		if got := get(token); !reflect.DeepEqual(got, want) {
			t.Fatalf("feed differs from the latest 50 persisted comments: thread=%q count=%d", got.Thread, len(got.Comments))
		}
	}
	check(f.owner)
	check(f.main)
	f.stop()
	f.worker = rand.Text() + rand.Text()
	f.start()
	check(f.main)
	cli := f.call(f.owner, "", "comments")
	raw, err := json.Marshal(cli)
	if err != nil {
		t.Fatal(err)
	}
	var got domain.CommentFeed
	if err := json.Unmarshal(raw, &got); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatal("owner CLI feed differs after restart")
	}
	if denied := f.call(f.worker, string(domain.Denied), "comments"); len(denied) != 1 {
		t.Fatal("worker denial included unexpected fields")
	}
	unauth := client.Client{Addr: f.addr, Token: rand.Text()}
	if raw, err := unauth.Call(ctx, "GET", path, nil); err == nil || string(raw) != "{\"error\":\"unauthenticated\"}\n" {
		t.Fatal("invalid identity did not receive an authentication-only error")
	}
	status := f.call(f.main, "", "status")
	if len(status) != 4 || status["thread_id"] != domain.Thread || status["run_count"] != 0.0 || status["approval_count"] != 0.0 || status["comment_count"] != float64(len(entries)) {
		t.Fatalf("unexpected status metadata: %v", status)
	}
	c := client.Client{Addr: f.addr, Token: f.main}
	metadata, err := c.Call(ctx, "GET", "/v1/threads/ledger/deliveries", nil)
	if err != nil || strings.Contains(string(metadata), marker) || strings.Contains(string(metadata), "NONCOMMENT-FIXTURE") {
		t.Fatal("delivery metadata unavailable or contains event detail")
	}
}
