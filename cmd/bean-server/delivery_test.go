//go:build linux || darwin

package main

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
)

const before = "# 账本导出\n\n金额合计 12.50。\n"
const after = "# 三月账本导出\n\n金额合计 12.50。\n"
const expectedHash = "bacf8a091cb8254d771e0e84dff728f1f3c006a96aa77fc91602f3da0e26c630"

func titleProject(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{t: t, root: t.TempDir(), dsn: database(t), owner: rand.Text() + rand.Text(), main: rand.Text() + rand.Text(), worker: rand.Text() + rand.Text()}
	put(t, f.root, domain.Report, before)
	put(t, f.root, "private/note.md", rand.Text())
	f.start()
	t.Cleanup(f.stop)
	return f
}
func put(t *testing.T, root, path, body string) {
	t.Helper()
	p := filepath.Join(root, path)
	if e := os.MkdirAll(filepath.Dir(p), 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(p, []byte(body), 0600); e != nil {
		t.Fatal(e)
	}
}
func fileIs(t *testing.T, root, path, want string) {
	t.Helper()
	b, e := os.ReadFile(filepath.Join(root, path))
	if e != nil || string(b) != want {
		t.Fatalf("unexpected bytes in %s: %v", path, e)
	}
}
func plan(t *testing.T, f *fixture, versioned bool) string {
	t.Helper()
	args := []string{"draft", "三月账本导出", "main"}
	if versioned {
		args = append(args, "version")
	}
	d := f.call(f.main, "", args...)
	h := d["sha256"].(string)
	f.call(f.owner, "", "approve", "1", h)
	return h
}

func TestVersionedReportApprovalBeforeDispatch(t *testing.T) {
	f := titleProject(t)
	draft := f.call(f.main, "", "draft", "三月账本导出", "main", "version")
	spec := domain.Spec{Path: domain.Report, Operation: domain.FirstLine, Title: "三月账本导出", Acceptor: "main", Output: domain.VersionPath}
	digest := spec.Digest()
	shown := f.call(f.owner, "", "show", "1")
	var shownSpec domain.Spec
	wireSpec, err := json.Marshal(shown["spec"])
	if err != nil || json.Unmarshal(wireSpec, &shownSpec) != nil || shownSpec != spec || shown["sha256"] != digest || shown["revision"] != 1.0 || !reflect.DeepEqual(draft, shown) {
		t.Fatalf("owner did not see the exact versioned draft: %v", shown)
	}
	checkNoRun := func(approvals, comments float64) {
		t.Helper()
		status := f.call(f.main, "", "status")
		if status["run_count"] != 0.0 || status["approval_count"] != approvals || status["comment_count"] != comments {
			t.Fatalf("unexpected discussion state: %v", status)
		}
		fileIs(t, f.root, domain.Report, before)
		if _, err := os.Lstat(filepath.Join(f.root, domain.VersionFile(1))); !os.IsNotExist(err) {
			t.Fatalf("unexpected versioned delivery: %v", err)
		}
	}
	f.call(f.main, "plan_not_approved", "delegate", "1", digest)
	checkNoRun(0, 0)
	f.call(f.owner, "", "comment", "同意")
	f.call(f.main, "plan_not_approved", "delegate", "1", digest)
	f.call(f.main, "scope_denied", "approve", "1", digest)
	f.call(f.owner, "stale_revision", "approve", "1", strings.Repeat("0", 64))
	checkNoRun(0, 1)

	approved := f.call(f.owner, "", "approve", "1", digest)
	if approved["approved_by"] != "owner" || approved["approved_at"] == nil || approved["active"] != true {
		t.Fatalf("missing approval receipt: %v", approved)
	}
	f.stop()
	f.start()
	second := f.call(f.main, "", "draft", "四月账本导出", "main", "version")
	f.call(f.main, "plan_not_approved", "delegate", "2", second["sha256"].(string))
	if reopened := f.call(f.owner, "", "show", "1"); !reflect.DeepEqual(approved, reopened) {
		t.Fatalf("approval changed after reopening: %v", reopened)
	}
	checkNoRun(1, 1)
	t.Logf("synthetic fixture owner: revision=1 plan=%s approver=%s approved_at=%s report_before_after=%s run_count=0", digest, approved["approved_by"], approved["approved_at"], domain.Hash([]byte(before)))
}

func TestTwoFixturePrograms(t *testing.T) {
	f := titleProject(t)
	h := plan(t, f, true)
	approval := f.call(f.owner, "", "show", "1")
	if approval["sha256"] != h || approval["active"] != true || approval["approved_by"] != "owner" || approval["approved_at"] == nil {
		t.Fatalf("missing owner approval for the fixture plan: %v", approval)
	}
	f.stop()
	f.start()
	if reopened := f.call(f.main, "", "show", "1"); !reflect.DeepEqual(reopened, approval) {
		t.Fatalf("expected the same approved plan after restarting: %v", reopened)
	}
	prog, e := os.Executable()
	if e != nil {
		t.Fatal(e)
	}
	// The main program stays alive independently while the worker processes its claim.
	cmd := exec.CommandContext(t.Context(), prog, "fixture-main", "1", h)
	cmd.Dir = t.TempDir()
	cmd.Env = []string{"BEAN_TEST_CLI=1", "BEAN_TOKEN=" + f.main, "BEAN_ADDR=" + f.addr}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	pipe, e := cmd.StdoutPipe()
	if e != nil {
		t.Fatal(e)
	}
	if e = cmd.Start(); e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			cmd.Process.Kill()
			cmd.Wait()
		}
	})
	dec := json.NewDecoder(bufio.NewReader(pipe))
	var queued, accepted domain.Delivery
	if e = dec.Decode(&queued); e != nil || queued.RunState != "queued" || queued.IssueState != "open" {
		t.Fatalf("queue: %+v %v", queued, e)
	}
	id := strconv.Itoa(queued.Run)
	f.call(f.worker, "scope_denied", "delivery", id)
	f.call(f.main, "scope_denied", "fixture-worker", id)
	w := f.call(f.worker, "", "fixture-worker", id)
	if w["write_state"] != "written" || w["run_state"] != "succeeded" {
		t.Fatal(w)
	}
	if e = dec.Decode(&accepted); e != nil {
		t.Fatalf("main: %v", e)
	}
	if e = cmd.Wait(); e != nil {
		t.Fatalf("main: %v %s", e, stderr.String())
	}
	if accepted.Run != queued.Run || accepted.Issue != queued.Issue || accepted.AcceptedBy != "main" || accepted.IssueState != "accepted" || accepted.AcceptedHash != expectedHash || accepted.ActualPath != domain.VersionFile(queued.Run) {
		t.Fatal(accepted)
	}
	fileIs(t, f.root, accepted.ActualPath, after)
	fileIs(t, f.root, domain.Report, before)
	display := exec.CommandContext(t.Context(), prog, "open", id)
	display.Env = []string{"BEAN_TEST_CLI=1", "BEAN_TOKEN=" + f.main, "BEAN_ADDR=" + f.addr}
	rendered, e := display.Output()
	if e != nil || string(rendered) != after {
		t.Fatalf("open did not read the delivered file: %v", e)
	}
	inbox := f.call(f.owner, "", "inbox")
	if v := inbox["run_ids"].([]any); len(v) != 1 || v[0] != float64(queued.Run) {
		t.Fatal(inbox)
	}
	if status := f.call(f.main, "", "status"); status["approval_count"] != 1.0 || status["run_count"] != 1.0 {
		t.Fatalf("expected one approval and one run: %v", status)
	}
	f.stop()
	f.start()
	v := f.call(f.main, "", "delivery", id)
	if v["accepted_by"] != "main" || v["candidate_sha256"] != expectedHash {
		t.Fatal(v)
	}
	t.Logf("fixture-main + fixture-worker: thread=%s issue=%d run=%d input=%s file=%s sha256=%s signed_by=%s", accepted.Thread, accepted.Issue, accepted.Run, accepted.InputHash, accepted.ActualPath, accepted.AcceptedHash, accepted.AcceptedBy)
	if parent := os.Getenv("BEAN_TEST_EVIDENCE_DIR"); parent != "" {
		out, e := os.MkdirTemp(parent, "ba02-")
		if e != nil {
			t.Fatal(e)
		}
		record, e := json.MarshalIndent(map[string]any{"evidence": "fixture", "plan_sha256": h, "approval": approval, "receipt": accepted}, "", "  ")
		if e != nil {
			t.Fatal(e)
		}
		put(t, out, accepted.ActualPath, string(rendered))
		put(t, out, "receipt.json", string(record)+"\n")
		t.Log("sanitized fixture evidence:", out)
	}
}
func TestPreserveEditsAndCandidate(t *testing.T) {
	f := titleProject(t)
	h := plan(t, f, true)
	f.call(f.main, "", "delegate", "1", h)
	put(t, f.root, domain.Report, "# 我改过\n")
	f.call(f.worker, "preimage_changed", "fixture-worker", "1")
	v := f.call(f.main, "", "delivery", "1")
	if v["issue_state"] != "awaiting_acceptance" || v["actual_path"] != nil || v["write_state"] != "preimage_changed" {
		t.Fatal(v)
	}
	fileIs(t, f.root, domain.Report, "# 我改过\n")
	fileIs(t, f.root, v["candidate_path"].(string), after)
	f.call(f.main, "artifact_pending", "accept", "1", expectedHash)
}
func TestOriginalRequiredAndRefusal(t *testing.T) {
	f := titleProject(t)
	h := plan(t, f, false)
	f.call(f.main, "", "delegate", "1", h)
	f.call(f.worker, "artifact_pending", "fixture-worker", "1")
	f.call(f.main, "artifact_pending", "accept", "1", expectedHash)
	fileIs(t, f.root, domain.Report, before)
	fileIs(t, f.root, domain.CandidateFile(1), after)
	// Simulate the human reconciling the original after reviewing the independent candidate.
	put(t, f.root, domain.Report, after)
	f.call(f.worker, "", "publish", "1")
	f.call(f.owner, "scope_denied", "accept", "1", expectedHash)
	f.call(f.main, "artifact_mismatch", "accept", "1", domain.Hash([]byte(before)))
	put(t, f.root, domain.Report, "# 另一处改动\n")
	f.call(f.main, "artifact_pending", "accept", "1", expectedHash)
	put(t, f.root, domain.Report, after)
	a := f.call(f.main, "", "accept", "1", expectedHash)
	if a["actual_path"] != domain.Report || a["accepted_by"] != "main" {
		t.Fatal(a)
	}
}

func TestSignedReceiptSurvivesNewApproval(t *testing.T) {
	f := titleProject(t)
	h := plan(t, f, true)
	for _, id := range []string{"1", "2"} {
		f.call(f.main, "", "delegate", "1", h)
		f.call(f.worker, "", "fixture-worker", id)
	}
	first := f.call(f.main, "", "accept", "1", expectedHash)
	next := f.call(f.main, "", "draft", "四月账本导出", "main", "version")
	f.call(f.owner, "", "approve", "2", next["sha256"].(string))
	back := f.call(f.main, "", "accept", "1", expectedHash)
	a, _ := json.Marshal(first)
	b, _ := json.Marshal(back)
	if !bytes.Equal(a, b) {
		t.Fatal("old receipt changed")
	}
	f.call(f.main, "artifact_mismatch", "accept", "1", domain.Hash(nil))
	f.call(f.owner, "scope_denied", "accept", "1", expectedHash)
	f.call(f.main, "plan_not_approved", "accept", "2", expectedHash)
}
func TestOccupiedOutputAndWrongWorkerResult(t *testing.T) {
	f := titleProject(t)
	h := plan(t, f, true)
	f.call(f.main, "", "delegate", "1", h)
	c := client.Client{Addr: f.addr, Token: f.worker}
	ctx := t.Context()
	var work domain.Work
	var d domain.Delivery
	if e := c.Value(ctx, "POST", "/v1/runs/1/claim", nil, &work); e != nil || string(work.Input) != before || work.InputHash != domain.Hash([]byte(before)) {
		t.Fatal("selected bytes", e)
	}
	if _, e := c.Call(ctx, "POST", "/v1/runs/1/complete", map[string][]byte{"candidate": []byte(after)}); e != domain.WrongState {
		t.Fatal(e)
	}
	if e := c.Value(ctx, "POST", "/v1/runs/1/start", map[string]string{"sha256": work.InputHash}, &d); e != nil {
		t.Fatal(e)
	}
	if _, e := c.Call(ctx, "POST", "/v1/runs/1/complete", map[string][]byte{"candidate": []byte("# bad\n")}); e != domain.BadArtifact {
		t.Fatal(e)
	}
	if e := c.Value(ctx, "POST", "/v1/runs/1/complete", map[string][]byte{"candidate": []byte(after)}, &d); e != nil {
		t.Fatal(e)
	}
	put(t, f.root, domain.VersionFile(1), "已有文件\n")
	f.call(f.worker, "artifact_pending", "publish", "1")
	f.call(f.main, "artifact_pending", "accept", "1", expectedHash)
	fileIs(t, f.root, domain.VersionFile(1), "已有文件\n")
	fileIs(t, f.root, domain.CandidateFile(1), after)
}

func rejectDeliveryDiff(t *testing.T, f *fixture, token, run, want string) {
	t.Helper()
	stdout, stderr, err := deliveryDiffCommand(t, f.addr, token, run)
	if err == nil || len(stdout) != 0 || stderr != want+"\n" {
		t.Fatalf("want %q and empty output, got err=%v stderr=%q and %d bytes", want, err, stderr, len(stdout))
	}
}

func TestDeliveryDiffPublishedReportCLI(t *testing.T) {
	f := titleProject(t)
	const oldTitle = "# 账本导出\t\x1b\n"
	const newTitle = "# 三月账本导出\n"
	const body = "\n重复行\n重复行\n无末尾换行"
	const original, published = oldTitle + body, newTitle + body
	put(t, f.root, domain.Report, original)
	h := plan(t, f, true)
	f.call(f.main, "", "delegate", "1", h)
	rejectDeliveryDiff(t, f, f.main, "1", "artifact_pending")
	rejectDeliveryDiff(t, f, f.main, "999", "not_found")
	rejectDeliveryDiff(t, f, f.main, "0", "invalid_request")
	f.call(f.worker, "", "fixture-worker", "1")
	unsigned := f.call(f.main, "", "delivery", "1")
	want := deliveryDiff{Run: 1, Path: domain.VersionFile(1), InputHash: domain.Hash([]byte(original)),
		OutputHash: domain.Hash([]byte(published)), Changed: true, Removed: []lineChange{{1, oldTitle}}, Added: []lineChange{{1, newTitle}}}
	// The original can change after publication. Diff still compares the bytes saved at dispatch.
	const edited = "# 当前工作区\n"
	put(t, f.root, domain.Report, edited)
	owner := expectDeliveryDiff(t, f, f.owner, want)
	main := expectDeliveryDiff(t, f, f.main, want)
	if !bytes.Equal(owner, main) || !bytes.Contains(main, []byte(`\t\u001b\n`)) {
		t.Fatal("diff output is inconsistent or contains unescaped controls")
	}
	rejectDeliveryDiff(t, f, f.worker, "1", "scope_denied")
	rejectDeliveryDiff(t, f, "unknown", "1", "unauthenticated")
	fileIs(t, f.root, domain.Report, edited)
	fileIs(t, f.root, want.Path, published)
	put(t, f.root, want.Path, "# 文件已改动\n")
	rejectDeliveryDiff(t, f, f.main, "1", "artifact_pending")
	if err := os.Remove(filepath.Join(f.root, want.Path)); err != nil {
		t.Fatal(err)
	}
	rejectDeliveryDiff(t, f, f.main, "1", "artifact_pending")
	put(t, f.root, want.Path, published)
	if unsigned["issue_state"] != "awaiting_acceptance" || !reflect.DeepEqual(unsigned, f.call(f.main, "", "delivery", "1")) {
		t.Fatal("diff changed the unsigned delivery")
	}
	put(t, f.root, domain.Report, original)
	f.call(f.main, "", "accept", "1", want.OutputHash)
	signed := f.call(f.main, "", "delivery", "1")
	expectDeliveryDiff(t, f, f.owner, want)
	if signed["issue_state"] != "accepted" || !reflect.DeepEqual(signed, f.call(f.main, "", "delivery", "1")) {
		t.Fatal("diff changed the signed delivery")
	}
}

func TestDeliveryDiffLegacyReportCLI(t *testing.T) {
	f := titleProject(t)
	h := plan(t, f, false)
	f.call(f.main, "", "delegate", "1", h)
	f.call(f.worker, "artifact_pending", "fixture-worker", "1")
	fileIs(t, f.root, domain.CandidateFile(1), after)
	rejectDeliveryDiff(t, f, f.main, "1", "artifact_pending")
	put(t, f.root, domain.Report, after)
	f.call(f.worker, "", "publish", "1")
	expectDeliveryDiff(t, f, f.main, deliveryDiff{Run: 1, Path: domain.Report, InputHash: domain.Hash([]byte(before)),
		OutputHash: expectedHash, Changed: true, Removed: []lineChange{{1, "# 账本导出\n"}}, Added: []lineChange{{1, "# 三月账本导出\n"}}})
	f.call(f.main, "", "delegate", "1", h)
	f.call(f.worker, "", "fixture-worker", "2")
	expectDeliveryDiff(t, f, f.main, deliveryDiff{Run: 2, Path: domain.Report, InputHash: expectedHash,
		OutputHash: expectedHash, Removed: []lineChange{}, Added: []lineChange{}})
}
