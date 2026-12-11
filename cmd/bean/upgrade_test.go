package main

import (
	"os"
	"testing"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/store/postgres"
	"github.com/jackc/pgx/v5"
)

func TestUpgradeFromBA01(t *testing.T) {
	dsn := database(t)
	ctx := t.Context()
	c, e := pgx.Connect(ctx, dsn)
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close(ctx)
	first, e := os.ReadFile("../../internal/store/postgres/001.sql")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = c.Exec(ctx, string(first)); e != nil {
		t.Fatal(e)
	}
	if _, e = c.Exec(ctx, "CREATE TABLE bean_migrations (name text PRIMARY KEY); INSERT INTO bean_migrations VALUES ('001.sql')"); e != nil {
		t.Fatal(e)
	}
	s := domain.Spec{Path: domain.Report, Operation: domain.FirstLine, Title: "三月账本导出", Acceptor: "main"}
	if _, e = c.Exec(ctx, "INSERT INTO bean_revisions(revision,title,acceptor,digest,approved_by,approved_at) VALUES(1,$1,$2,$3,'owner',now())", s.Title, s.Acceptor, s.Digest()); e != nil {
		t.Fatal(e)
	}
	if _, e = c.Exec(ctx, "UPDATE bean_thread SET latest=1,active=1"); e != nil {
		t.Fatal(e)
	}
	db, e := postgres.Open(ctx, dsn)
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	p, e := db.Plan(ctx, 1)
	if e != nil || !p.Active || p.Spec != s || p.Digest != s.Digest() || p.ApprovedBy == nil || *p.ApprovedBy != "owner" {
		t.Fatal(p, e)
	}
	s.Output = domain.VersionPath
	next, e := db.Draft(ctx, "main", domain.DraftInput{Spec: s})
	if e != nil || next.Digest == p.Digest {
		t.Fatal(next, e)
	}
	// The compatibility view is the exact table contract queried by BA-01:
	// every row it can show still has the original approval semantics.
	var rows int
	if e = c.QueryRow(ctx, "SELECT count(*) FROM bean_revisions WHERE revision IN (1,2)").Scan(&rows); e != nil || rows != 1 {
		t.Fatal(rows, e)
	}
	tag, e := c.Exec(ctx, "UPDATE bean_revisions SET approved_by='owner',approved_at=now() WHERE revision=2")
	if e != nil || tag.RowsAffected() != 0 {
		t.Fatal("BA-01 could approve an undisplayed destination", e)
	}
	back, e := db.Plan(ctx, 2)
	if e != nil || back.ApprovedBy != nil {
		t.Fatal(back, e)
	}
}
