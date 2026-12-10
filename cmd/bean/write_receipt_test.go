//go:build linux || darwin

package main

import (
	"bytes"
	"testing"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/coding"
	"github.com/16deng/bean-agent/internal/domain"
)

func TestWriteReceiptReadsSignedCodingFile(t *testing.T) {
	f := codingProject(t)
	sel, _ := codePlan(t, f)
	f.call(f.main, "", "delegate", "1", sel.Digest)
	c := client.Client{Addr: f.addr, Token: f.worker}
	ctx := t.Context()
	var job domain.Work
	if err := c.Value(ctx, "POST", "/v1/runs/1/claim", nil, &job); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Call(ctx, "POST", "/v1/runs/1/start", map[string]string{"sha256": job.InputHash}); err != nil {
		t.Fatal(err)
	}
	fix := bytes.Replace(job.Input, []byte("day > start && day <= next"), []byte("day >= start && day < next"), 1)
	hash := domain.Hash(fix)
	if _, err := c.Report(ctx, 1, job.Attempt, hash, fix); err != nil {
		t.Fatal(err)
	}
	if _, err := c.PublishCode(ctx, 1, "other", hash); err != domain.WrongAttempt {
		t.Fatal(err)
	}
	if _, err := c.PublishCode(ctx, 1, job.Attempt, job.InputHash); err != domain.BadArtifact {
		t.Fatal(err)
	}
	if v := f.call(f.main, "", "delivery", "1"); v["actual_path"] != nil {
		t.Fatal(v)
	}
	main := client.Client{Addr: f.addr, Token: f.main}
	if _, err := main.PublishCode(ctx, 1, job.Attempt, hash); err != domain.Denied {
		t.Fatal(err)
	}
	want := domain.WriteReceipt{Run: 1, Attempt: job.Attempt, Hash: hash, Path: domain.CodingFile(1)}
	if r, err := c.PublishCode(ctx, 1, job.Attempt, hash); err != nil || r != want {
		t.Fatal(r, err)
	}
	f.call(f.main, "", "accept", "1", hash)
	if r, err := c.PublishCode(ctx, 1, job.Attempt, hash); err != nil || r != want {
		t.Fatal("unchanged signature", r, err)
	}
	put(t, f.root, coding.Path, "// edited original\n")
	if _, err := c.PublishCode(ctx, 1, job.Attempt, hash); err != domain.Changed {
		t.Fatal("changed original", err)
	}
	put(t, f.root, coding.Path, string(job.Input))
	put(t, f.root, want.Path, "// edited delivery\n")
	if _, err := c.PublishCode(ctx, 1, job.Attempt, hash); err != domain.Changed {
		t.Fatal("changed signed delivery", err)
	}
	fileIs(t, f.root, want.Path, "// edited delivery\n")
	v := f.call(f.main, "", "delivery", "1")
	if v["accepted_sha256"] != hash || v["actual_file"] != nil {
		t.Fatal("historical signature was changed", v)
	}
}
