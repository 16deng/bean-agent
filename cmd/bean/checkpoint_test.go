//go:build linux || darwin

package main

import (
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/project"
	"github.com/16deng/bean-agent/internal/store/postgres"
)

const checkpointDir = "docs/aw/work/checkpoints/ledger"

func approvalCheckpointEvent(t *testing.T, f *fixture, rev int) domain.DiscussionEvent {
	t.Helper()
	c := client.Client{Addr: f.addr, Token: f.owner}
	p, err := c.Events(t.Context(), 0)
	if err != nil {
		t.Fatal(err)
	}
	var hit domain.DiscussionEvent
	for _, e := range p.Events {
		if e.Kind == "approved" && e.Revision == rev {
			if hit.Seq != 0 || e.Run != 0 {
				t.Fatalf("duplicate approval or unexpected Run: %+v", e)
			}
			hit = e
		}
	}
	if hit.Seq == 0 {
		t.Fatalf("missing approval event for revision %d", rev)
	}
	return hit
}

func waitCheckpoint(t *testing.T, f *fixture, seq, state, problem string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		r := f.call(f.owner, "", "checkpoint", "show", seq)
		if r["state"] == state && (problem == "" || r["problem"] == problem) {
			return r
		}
		if time.Now().After(deadline) {
			t.Fatalf("checkpoint %s did not reach %s %s: %v", seq, state, problem, r)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func TestApprovalCheckpointWriteback(t *testing.T) {
	f := setup(t)
	const comment = "private test comment that must not be written to disk"
	const firstGoal = "三月 <b>报表</b>"
	const secondGoal = "四月报表"
	put(t, f.root, "README.md", "owner's original README\n")
	f.call(f.main, "", "comment", comment)
	f.call(f.main, "not_found", "checkpoint", "show", "1")
	first := f.call(f.main, "", "draft", firstGoal, "main")["sha256"].(string)
	f.call(f.main, "scope_denied", "approve", "1", first)
	f.call(f.owner, "stale_revision", "approve", "1", strings.Repeat("0", 64))
	f.call(f.main, "not_found", "checkpoint", "show", "3")
	f.call(f.owner, "", "approve", "1", first)
	f.call(f.owner, "", "approve", "1", first)
	a := approvalCheckpointEvent(t, f, 1)
	aSeq := strconv.FormatInt(a.Seq, 10)
	pending := f.call(f.main, "", "checkpoint", "show", aSeq)
	if pending["state"] != "pending" || pending["path"] != nil || pending["revision"] != 1.0 || pending["event_seq"] != float64(a.Seq) {
		t.Fatalf("wrong receipt with writer offline: %v", pending)
	}
	f.call(f.main, "scope_denied", "checkpoint", "retry", aSeq)
	second := f.call(f.main, "", "draft", secondGoal, "owner")["sha256"].(string)
	f.call(f.owner, "", "approve", "2", second)
	b := approvalCheckpointEvent(t, f, 2)
	bSeq := strconv.FormatInt(b.Seq, 10)
	f.stop()

	db, err := postgres.Open(t.Context(), f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var secondContent []byte
	if err = db.Pool.QueryRow(t.Context(), `SELECT content FROM bean_approval_checkpoints WHERE event_seq=$1`, b.Seq).Scan(&secondContent); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(filepath.Join(f.root, checkpointDir)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("approval wrote while the project writer was offline: %v", err)
	}
	aBase := fmt.Sprintf("%s/%019d", checkpointDir, a.Seq)
	bPath := fmt.Sprintf("%s/%019d.md", checkpointDir, b.Seq)
	put(t, f.root, aBase+".md", "manually written checkpoint\n")
	// Recover a file published before its database acknowledgement.
	host, err := project.Open(f.root)
	if err != nil {
		t.Fatal(err)
	}
	err = host.Publish(bPath, secondContent)
	_ = host.Close()
	if err != nil {
		t.Fatal(err)
	}
	f.worker = rand.Text() + rand.Text()
	f.start()
	aw := waitCheckpoint(t, f, aSeq, "written", "")
	bw := waitCheckpoint(t, f, bSeq, "written", "")
	if aw["sha256"] != pending["sha256"] || aw["path"] != aBase+"-aw-"+aw["sha256"].(string)+".md" || bw["path"] != bPath {
		t.Fatalf("wrong write receipts: %v, %v", aw, bw)
	}
	firstContent, err := os.ReadFile(filepath.Join(f.root, aw["path"].(string)))
	if err != nil || domain.Hash(firstContent) != aw["sha256"] || domain.Hash(secondContent) != bw["sha256"] {
		t.Fatalf("written content does not match the approved checkpoints: %v", err)
	}
	firstText := string(firstContent)
	if !strings.Contains(firstText, first) || !strings.Contains(firstText, "\n    \""+firstGoal+"\"\n") || strings.Contains(firstText, secondGoal) || strings.Contains(firstText, comment) {
		t.Fatalf("checkpoint did not preserve the first approval's public facts: %q", firstText)
	}
	if !strings.Contains(string(secondContent), second) || !strings.Contains(string(secondContent), secondGoal) || strings.Contains(string(secondContent), comment) {
		t.Fatalf("wrong evidence for the second approval: %q", secondContent)
	}
	fileIs(t, f.root, aBase+".md", "manually written checkpoint\n")
	fileIs(t, f.root, bPath, string(secondContent))
	fileIs(t, f.root, "README.md", "owner's original README\n")
	f.call(f.worker, "scope_denied", "checkpoint", "show", aSeq)
	f.call(f.owner, "", "approve", "2", second)
	if status := f.call(f.main, "", "status"); status["run_count"] != 0.0 || status["approval_count"] != 2.0 {
		t.Fatal("checkpoint changed business state", status)
	}
	if entries, err := os.ReadDir(filepath.Join(f.root, checkpointDir)); err != nil || len(entries) != 3 {
		t.Fatalf("unexpected checkpoint files: %v %v", entries, err)
	}
	// A running bound service also exports approvals committed after startup.
	live := f.call(f.main, "", "draft", "五月报表", "main")["sha256"].(string)
	f.call(f.owner, "", "approve", "3", live)
	liveSeq := approvalCheckpointEvent(t, f, 3).Seq
	waitCheckpoint(t, f, strconv.FormatInt(liveSeq, 10), "written", "")
	newMain := rand.Text() + rand.Text()
	c := client.Client{Addr: f.addr, Token: f.owner}
	handoff := domain.MainHandoff{ExpectedEpoch: 1, Name: "checkpoint-main", Digest: domain.Hash([]byte(newMain))}
	if _, err := c.Call(t.Context(), "POST", "/v1/threads/ledger/main", handoff); err != nil {
		t.Fatal(err)
	}
	oldDigest := domain.Hash([]byte(f.main))
	stale := postgres.WithMainCredential(t.Context(), oldDigest, oldDigest)
	if _, err := db.ApprovalCheckpoint(stale, liveSeq); !errors.Is(err, domain.Denied) {
		t.Fatal("retired request received a checkpoint receipt", err)
	}
	if got := f.call(newMain, "", "checkpoint", "show", aSeq); !reflect.DeepEqual(got, aw) {
		t.Fatal("main handoff changed the exported receipt", got, aw)
	}
}

func TestApprovalCheckpointConflictRetry(t *testing.T) {
	f := setup(t)
	plan(t, f, false)
	e := approvalCheckpointEvent(t, f, 1)
	seq := strconv.FormatInt(e.Seq, 10)
	p := f.call(f.owner, "", "checkpoint", "show", seq)
	digest := p["sha256"].(string)
	base := fmt.Sprintf("%s/%019d", checkpointDir, e.Seq)
	primary, alternate := base+".md", base+"-aw-"+digest+".md"
	out := t.TempDir()
	link := filepath.Join(f.root, "docs/aw/work/checkpoints")
	if err := os.MkdirAll(filepath.Dir(link), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(out, link); err != nil {
		t.Fatal(err)
	}
	f.stop()
	f.worker = rand.Text() + rand.Text()
	f.start()
	waitCheckpoint(t, f, seq, "pending", "write_unavailable")
	if entries, err := os.ReadDir(out); err != nil || len(entries) != 0 {
		t.Fatalf("checkpoint writer followed a directory link: %v %v", entries, err)
	}
	f.stop()
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	put(t, f.root, primary, "owner's primary\n")
	put(t, f.root, alternate, "owner's alternate\n")
	f.start()
	conflict := waitCheckpoint(t, f, seq, "conflict", "file_conflict")
	if conflict["path"] != nil || conflict["sha256"] != digest {
		t.Fatal(conflict)
	}
	fileIs(t, f.root, primary, "owner's primary\n")
	fileIs(t, f.root, alternate, "owner's alternate\n")
	if err := os.Rename(filepath.Join(f.root, alternate), filepath.Join(f.root, "retained-alternate.md")); err != nil {
		t.Fatal(err)
	}
	f.call(f.main, "scope_denied", "checkpoint", "retry", seq)
	if now := f.call(f.owner, "", "checkpoint", "show", seq); !reflect.DeepEqual(conflict, now) {
		t.Fatal("conflict changed without an owner retry", now)
	}
	if queued := f.call(f.owner, "", "checkpoint", "retry", seq); queued["state"] != "pending" || queued["sha256"] != digest {
		t.Fatal("owner retry changed the fixed checkpoint", queued)
	}
	w := waitCheckpoint(t, f, seq, "written", "")
	b, err := os.ReadFile(filepath.Join(f.root, alternate))
	if err != nil || w["path"] != alternate || domain.Hash(b) != digest {
		t.Fatal("owner retry did not write the original bytes", w, err)
	}
	fileIs(t, f.root, primary, "owner's primary\n")
	fileIs(t, f.root, "retained-alternate.md", "owner's alternate\n")
	if repeated := f.call(f.owner, "", "checkpoint", "retry", seq); !reflect.DeepEqual(w, repeated) {
		t.Fatal("retry changed a written receipt", repeated, w)
	}
}
