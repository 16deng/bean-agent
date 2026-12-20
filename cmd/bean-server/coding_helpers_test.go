//go:build linux || darwin

package main

import (
	"crypto/rand"
	"testing"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/coding"
	"github.com/16deng/bean-agent/internal/domain"
)

func codingProject(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{t: t, root: t.TempDir(), dsn: database(t), owner: rand.Text() + rand.Text(), main: rand.Text() + rand.Text(), worker: rand.Text() + rand.Text()}
	put(t, f.root, coding.Path, string(coding.Baseline))
	put(t, f.root, "private/unselected.md", rand.Text())
	f.start()
	t.Cleanup(f.stop)
	return f
}

func codePlan(t *testing.T, f *fixture, note ...[]byte) (domain.Selection, domain.Plan) {
	t.Helper()
	want := domain.CodingSpec("main")
	var h string
	if len(note) == 0 {
		h = f.call(f.main, "", "draft-code", "main")["sha256"].(string)
	} else {
		h = draftNote(t, f, note[0]).Digest
		want.KnowledgeHash = domain.Hash(note[0])
	}
	f.call(f.main, "plan_not_approved", "delegate", "1", h)
	f.call(f.main, "scope_denied", "approve", "1", h)
	f.call(f.owner, "", "approve", "1", h)
	s := domain.Selection{Revision: 1, Digest: h}
	var p domain.Plan
	if e := (client.Client{Addr: f.addr, Token: f.main}).Value(t.Context(), "GET", "/v1/plans/ledger/revisions/1", nil, &p); e != nil || p.Authorizes(s) != nil || p.Spec != want {
		t.Fatalf("coding approval invalid: %v", e)
	}
	return s, p
}
