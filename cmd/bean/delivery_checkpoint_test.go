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
)

func TestDeliveryDecisionCheckpoints(t *testing.T) {
	f := codingProject(t)
	const blockedDir = "docs/aw/work/checkpoints"
	const handNote = "owner's original note occupying the output directory\n"
	const comment = "synthetic private discussion text"
	const reason = "Use direct half-open bounds."
	const evidence = "Inspect the A source.\nVerify the bounds with the same tests."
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
	for _, want := range []string{fmt.Sprintf("Issue %d · Run 1 · Attempt %s", issue, attemptA), hashA, "bean review-status 1", strconv.Quote(reason), strconv.Quote(evidence)} {
		if !strings.Contains(ret, want) || strings.Contains(ret, hashB) {
			t.Fatalf("returned checkpoint must identify A and its exact review: expected %q in %q", want, ret)
		}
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
