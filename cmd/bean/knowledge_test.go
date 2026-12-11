//go:build linux || darwin

package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"testing"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

func draftNote(t *testing.T, f *fixture, body []byte) domain.Plan {
	t.Helper()
	prog, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), prog, "draft-code", "main", "--knowledge-stdin")
	cmd.Env = []string{"BEAN_TEST_CLI=1", "BEAN_ADDR=" + f.addr, "BEAN_TOKEN=" + f.main}
	cmd.Stdin = bytes.NewReader(body)
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	var p domain.Plan
	if err := json.Unmarshal(out, &p); err != nil || p.Spec.KnowledgeHash != domain.Hash(body) || p.Digest != p.Spec.Digest() || p.KnowledgeText != string(body) {
		t.Fatal(p, err)
	}
	return p
}

func TestOnlyRunningAttemptReadsPinnedKnowledge(t *testing.T) {
	f := codingProject(t)
	text := []byte("# March\r\n\r\n月初计入当月。\r\n")
	sel, p := codePlan(t, f, text)
	f.call(f.main, "", "delegate", "1", sel.Digest)
	f.call(f.main, "", "delegate", "1", sel.Digest)
	ctx := t.Context()
	w := client.Client{Addr: f.addr, Token: f.worker}
	claim := func(id string) (work domain.Work) {
		t.Helper()
		if err := w.Value(ctx, "POST", "/v1/runs/"+id+"/claim", nil, &work); err != nil || work.Spec.KnowledgeHash != p.Spec.KnowledgeHash {
			t.Fatal(work, err)
		}
		return
	}
	one, two := claim("1"), claim("2")
	hash := p.Spec.KnowledgeHash
	deny := func(c client.Client, run int, attempt, hash string, want error) {
		t.Helper()
		if note, err := c.Knowledge(ctx, run, attempt, hash); note.Text != "" || err != want {
			t.Fatal("unexpected disclosure", err)
		}
	}
	deny(w, 1, one.Attempt, hash, domain.Missing)
	if _, err := w.Call(ctx, "POST", "/v1/runs/1/start", map[string]string{"sha256": one.InputHash}); err != nil {
		t.Fatal(err)
	}
	newPlan := draftNote(t, f, []byte("# April\nprivate to another revision\n"))
	deny(w, 1, two.Attempt, hash, domain.Missing)
	deny(w, 2, one.Attempt, hash, domain.Missing)
	deny(w, 1, one.Attempt, newPlan.Spec.KnowledgeHash, domain.Missing)
	deny(client.Client{Addr: f.addr, Token: f.main}, 1, one.Attempt, hash, domain.Denied)
	f.stop()
	f.start()
	w.Addr = f.addr
	if note, err := w.Knowledge(ctx, 1, one.Attempt, hash); err != nil || note.Text != string(text) {
		t.Fatal(note, err)
	}
	f.call(f.owner, "", "approve", "2", newPlan.Digest)
	deny(w, 1, one.Attempt, hash, domain.Missing)
}

func TestApprovedKnowledgeIsAnExactSnapshot(t *testing.T) {
	f := codingProject(t)
	v1 := []byte("# 三月规则\r\n月初包含，次月月初排除。\r\n")
	one := draftNote(t, f, v1)
	f.call(f.worker, "scope_denied", "show", "1")
	f.call(f.main, "plan_not_approved", "delegate", "1", one.Digest)
	f.call(f.owner, "stale_revision", "approve", "1", one.Spec.KnowledgeHash)
	f.call(f.owner, "", "approve", "1", one.Digest)
	two := draftNote(t, f, []byte("# 第二版\n另一项知识。\n"))
	f.stop()
	f.start()
	p := f.call(f.owner, "", "show", "1")
	if p["knowledge_text"] != string(v1) || p["sha256"] != one.Digest || p["approved_by"] != "owner" || two.Digest == one.Digest {
		t.Fatal(p, two)
	}
	ctx := t.Context()
	db, err := pgx.Connect(ctx, f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(ctx)
	var oldVisible bool
	if err = db.QueryRow(ctx, "SELECT EXISTS(SELECT FROM bean_specs WHERE revision=$1)", one.Revision).Scan(&oldVisible); err != nil || oldVisible {
		t.Fatal("legacy reader sees an incomplete scope", err)
	}
	c := client.Client{Addr: f.addr, Token: f.main}
	for _, body := range [][]byte{nil, {0xff}, bytes.Repeat([]byte("x"), domain.MaxKnowledgeBytes+1), []byte("different")} {
		in := domain.DraftInput{Spec: one.Spec, KnowledgeBytes: body}
		if _, err := c.Call(ctx, "POST", "/v1/plans/ledger/revisions", in); err != domain.Invalid {
			t.Fatal("accepted mismatched or invalid note", err)
		}
	}
}
