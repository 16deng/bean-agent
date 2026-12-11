//go:build linux || darwin

package main

import (
	"bytes"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/store/postgres"
)

func TestDeliveryDecisionCheckpoints(t *testing.T) {
	f := codingProject(t)
	const blockedDir = "docs/aw/work/checkpoints"
	const handNote = "owner's original note occupying the output directory\n"
	const comment = "synthetic private discussion text"
	const evidencePrefix = "Inspect the source and verify direct bounds.\n~~~\n"
	reason := strings.Repeat("\\", 2000)
	evidence := evidencePrefix + strings.Repeat("\\", 2000-len(evidencePrefix))
	put(t, f.root, blockedDir, handNote)
	f.call(f.main, "", "comment", comment)
	planSHA := f.call(f.main, "", "draft-code", "main", "--review-owner")["sha256"].(string)
	f.call(f.owner, "", "approve", "1", planSHA)
	a := f.call(f.main, "", "delegate", "1", planSHA)
	issue := int(a["issue_id"].(float64))
	attemptA, hashA, _ := publishReviewVersion(t, f, "1", "!(day < start || day >= next)", false)
	for range 2 {
		f.call(f.owner, "", "review", "1", attemptA, hashA, "changes_requested", reason, evidence)
	}
	f.call(f.worker, "", "publish", "1")
	f.call(f.main, "review_required", "accept", "1", hashA)
	b := f.call(f.main, "", "rework", "1", attemptA, hashA)
	if b["issue_id"] != float64(issue) || b["run_id"] != 2.0 {
		t.Fatalf("replacement changed the original Issue: %v", b)
	}
	attemptB, hashB, candidateB := publishReviewVersion(t, f, "2", "day >= start && day < next", true)
	if attemptA == attemptB || hashA == hashB {
		t.Fatal("expected two distinct candidates")
	}
	f.call(f.main, "review_required", "accept", "2", hashB)
	f.call(f.owner, "", "review", "2", attemptB, hashB, "approved", "direct bounds verified", "exact replacement source and tests")

	pathB := filepath.Join(f.root, domain.CodingFile(2))
	backupB := pathB + ".checkpoint-test-backup"
	if err := os.Rename(pathB, backupB); err != nil {
		t.Fatal(err)
	}
	f.call(f.main, "artifact_pending", "accept", "2", hashB)
	c := client.Client{Addr: f.addr, Token: f.main}
	before, err := c.Events(t.Context(), 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range before.Events {
		if event.Kind == "accepted" {
			t.Fatalf("failed acceptance created an event: %+v", event)
		}
	}
	if err = os.Rename(backupB, pathB); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		signed := f.call(f.main, "", "accept", "2", hashB)
		if signed["accepted_by"] != "main" || signed["accepted_sha256"] != hashB || signed["issue_state"] != "accepted" {
			t.Fatalf("unexpected acceptance receipt: %v", signed)
		}
	}
	page, err := c.Events(t.Context(), 0)
	if err != nil {
		t.Fatal(err)
	}
	decisions := make(map[string]domain.DiscussionEvent)
	for _, event := range page.Events {
		switch event.Kind {
		case "approved", "review.changes_requested", "review.approved", "accepted":
			if _, exists := decisions[event.Kind]; exists {
				t.Fatalf("duplicate decision: %+v", event)
			}
			decisions[event.Kind] = event
		}
	}
	approval, returned, reviewed, signed := decisions["approved"], decisions["review.changes_requested"], decisions["review.approved"], decisions["accepted"]
	if approval.Seq <= 0 || approval.Run != 0 || returned.Run != 1 || reviewed.Run != 2 || signed.Run != 2 || approval.Seq >= returned.Seq || returned.Seq >= reviewed.Seq || reviewed.Seq >= signed.Seq {
		t.Fatal("incorrect business event history", decisions)
	}
	seqArg := func(e domain.DiscussionEvent) string { return strconv.FormatInt(e.Seq, 10) }
	awaiting := waitCheckpoint(t, f, seqArg(signed), "pending", "write_unavailable")
	if awaiting["path"] != nil || awaiting["kind"] != "accepted" {
		t.Fatal("incorrect receipt with the writer blocked", awaiting)
	}
	f.call(f.main, "not_found", "checkpoint", "show", seqArg(reviewed))
	f.call(f.worker, "scope_denied", "checkpoint", "show", seqArg(signed))
	f.call(f.main, "scope_denied", "checkpoint", "retry", seqArg(signed))
	f.stop()
	const savedNote = "preserved-project-note.md"
	if err := os.Rename(filepath.Join(f.root, blockedDir), filepath.Join(f.root, savedNote)); err != nil {
		t.Fatal(err)
	}
	f.start()
	read := func(event domain.DiscussionEvent) (string, string) {
		t.Helper()
		written := waitCheckpoint(t, f, seqArg(event), "written", "")
		path := filepath.Join(f.root, written["path"].(string))
		body, err := os.ReadFile(path)
		if err != nil || written["kind"] != event.Kind || written["revision"] != 1.0 || written["event_seq"] != float64(event.Seq) || domain.Hash(body) != written["sha256"] {
			t.Fatalf("incorrect written receipt for %+v: %v, %v", event, written, err)
		}
		if !bytes.Contains(body, []byte(planSHA)) || bytes.Contains(body, []byte(comment)) {
			t.Fatalf("incorrect checkpoint scope for %+v: %q", event, body)
		}
		if event.Kind == "accepted" && written["sha256"] != awaiting["sha256"] {
			t.Fatal("acceptance checkpoint changed while pending", written, awaiting)
		}
		return path, string(body)
	}
	read(approval)
	_, ret := read(returned)
	for _, want := range []string{fmt.Sprintf("Issue %d · Run 1 · Attempt %s", issue, attemptA), hashA, "bean review-status 1"} {
		if !strings.Contains(ret, want) || strings.Contains(ret, hashB) {
			t.Fatalf("returned checkpoint must identify A and its exact review: expected %q in %q", want, ret)
		}
	}
	if checkpointLiteral(t, ret, "Review reason") != reason || checkpointLiteral(t, ret, "Review evidence") != evidence {
		t.Fatal("checkpoint changed the reviewer's literal text")
	}
	signPath, sign := read(signed)
	if !strings.Contains(sign, fmt.Sprintf("Issue %d · Run 2 · Attempt %s", issue, attemptB)) || !strings.Contains(sign, hashB) || strings.Contains(sign, hashA) || !strings.Contains(sign, "bean delivery 2") {
		t.Fatalf("accepted checkpoint must identify B: %q", sign)
	}
	_, afterLink, found := strings.Cut(sign, "[Accepted delivery](<")
	target, _, complete := strings.Cut(afterLink, ">)")
	unescaped, err := url.PathUnescape(target)
	if !found || !complete || err != nil || filepath.Join(filepath.Dir(signPath), filepath.FromSlash(unescaped)) != pathB {
		t.Fatalf("invalid accepted delivery link: %q, %v", target, err)
	}
	fileIs(t, f.root, domain.CodingFile(2), string(candidateB))
	fileIs(t, f.root, savedNote, handNote)
	if entries, err := os.ReadDir(filepath.Join(f.root, checkpointDir)); err != nil || len(entries) != 3 {
		t.Fatalf("expected three business checkpoints: %v %v", entries, err)
	}
	f.call(f.main, "", "accept", "2", hashB)
	if status := f.call(f.main, "", "status"); status["run_count"] != 2.0 || status["approval_count"] != 1.0 {
		t.Fatal("checkpoint recovery altered workflow state", status)
	}
}

func TestOriginalReportCheckpointsKeepSignedBytes(t *testing.T) {
	f := titleProject(t)
	const blockedDir = "docs/aw/work/checkpoints"
	const prefix = "# Original\n\n"
	put(t, f.root, domain.Report, prefix+strings.Repeat("~", domain.MaxReport-len(prefix)))
	put(t, f.root, blockedDir, "keep the original note\n")
	var signed [2][]byte
	for i, title := range []string{"Reviewed", "Followed"} {
		id := strconv.Itoa(i + 1)
		plan := f.call(f.main, "", "draft", title, "main")["sha256"].(string)
		f.call(f.owner, "", "approve", id, plan)
		f.call(f.main, "", "delegate", id, plan)
		f.call(f.worker, "artifact_pending", "fixture-worker", id)
		body, err := os.ReadFile(filepath.Join(f.root, domain.CandidateFile(i+1)))
		if err != nil || len(body) != domain.MaxReport {
			t.Fatalf("unexpected candidate size %d: %v", len(body), err)
		}
		signed[i] = body
		put(t, f.root, domain.Report, string(body))
		f.call(f.worker, "", "publish", id)
		accepted := f.call(f.main, "", "accept", id, domain.Hash(body))
		if accepted["actual_path"] != domain.Report || accepted["accepted_sha256"] != domain.Hash(body) {
			t.Fatal("unexpected original-path acceptance", accepted)
		}
	}
	if bytes.Equal(signed[0], signed[1]) {
		t.Fatal("original-path versions should differ")
	}
	c := client.Client{Addr: f.addr, Token: f.owner}
	p, err := c.Events(t.Context(), 0)
	if err != nil {
		t.Fatal(err)
	}
	var accepted []domain.DiscussionEvent
	for _, event := range p.Events {
		if event.Kind == "accepted" {
			accepted = append(accepted, event)
		}
	}
	if len(accepted) != 2 || accepted[0].Run != 1 || accepted[1].Run != 2 {
		t.Fatal("missing exact acceptance events", accepted)
	}
	db, err := postgres.Open(t.Context(), f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var approvals, total int
	if err = db.Pool.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM bean_approval_checkpoints),
		(SELECT count(*) FROM bean_checkpoints)`).Scan(&approvals, &total); err != nil || approvals != 2 || total != 4 {
		t.Fatalf("unexpected old and current writer queues: %d, %d (%v)", approvals, total, err)
	}
	f.stop()
	if err := os.Rename(filepath.Join(f.root, blockedDir), filepath.Join(f.root, "preserved.md")); err != nil {
		t.Fatal(err)
	}
	f.start()
	for i, event := range accepted {
		w := waitCheckpoint(t, f, strconv.FormatInt(event.Seq, 10), "written", "")
		path := filepath.Join(f.root, w["path"].(string))
		body, err := os.ReadFile(path)
		if err != nil || len(body) <= domain.MaxReport || domain.Hash(body) != w["sha256"] {
			t.Fatalf("incorrect large checkpoint for Run %d: %v", event.Run, err)
		}
		text := string(body)
		if !strings.Contains(text, "[Signed report snapshot](#signed-report-snapshot)") || !strings.Contains(text, domain.Hash(signed[i])) || checkpointLiteral(t, text, "Signed report snapshot") != string(signed[i]) {
			t.Fatalf("checkpoint did not retain the signed version for Run %d", event.Run)
		}
	}
	fileIs(t, f.root, domain.Report, string(signed[1]))
	fileIs(t, f.root, "preserved.md", "keep the original note\n")
}

func checkpointLiteral(t *testing.T, body, heading string) string {
	t.Helper()
	_, section, exists := strings.Cut(body, "\n## "+heading+"\n\n")
	fence, contents, open := strings.Cut(section, "\n")
	literal, _, closed := strings.Cut(contents, "\n"+fence+"\n")
	if !exists || !open || !closed || len(fence) < 3 || strings.Trim(fence, "~") != "" {
		t.Fatalf("missing literal Markdown block for %s", heading)
	}
	return literal
}
