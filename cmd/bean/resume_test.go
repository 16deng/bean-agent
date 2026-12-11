//go:build linux || darwin

package main

import (
	"testing"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/coding"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/live"
)

func TestResumeRefusesUnreservedCodingWork(t *testing.T) {
	f := codingProject(t)
	old, next, worker := checkedJob(t, f)
	o := live.Options{Main: client.Client{Addr: f.addr, Token: f.main}, Worker: worker}
	if _, e := live.Resume(t.Context(), o, 1, old.Attempt); e != domain.WrongAttempt {
		t.Fatal("old attempt", e)
	}
	put(t, f.root, coding.Path, "// owner edit\n")
	if _, e := live.Resume(t.Context(), o, 1, next); e != domain.Changed {
		t.Fatal("edited project", e)
	}
	fileIs(t, f.root, coding.Path, "// owner edit\n")
	if d := f.call(f.main, "", "delivery", "1"); d["run_state"] != "retry_ready" || d["accepted_sha256"] != nil {
		t.Fatal(d)
	}
}
