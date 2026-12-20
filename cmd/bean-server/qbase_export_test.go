//go:build linux || darwin

package main

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/control"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/qbase"
	"github.com/16deng/bean-agent/internal/store/postgres"
	"github.com/jackc/pgx/v5/pgxpool"
)

func runBeanWithEnv(bin string, env []string, args ...string) (stdout, stderr string, err error) {
	cmd := exec.Command(bin, args...)
	cmd.Env = env
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	err = cmd.Run()
	return outBuf.String(), errBuf.String(), err
}

func makeQBaseVaultFixture(t *testing.T, withMarker bool) string {
	t.Helper()
	vault := t.TempDir()
	dirs := []string{"raw/samples", "wiki", "works", "daily", "inbox", "assets/blobs", "projects/ledger"}
	if withMarker {
		dirs = append(dirs, ".qbase")
	}
	for _, d := range dirs {
		if err := os.MkdirAll(filepath.Join(vault, d), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if withMarker {
		if err := os.WriteFile(filepath.Join(vault, ".qbase/config.yaml"), []byte("protocol: qbase/v0\nname: export-vault\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(vault, "works/private.md"), []byte("human only\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return vault
}

func TestQBaseExportWorkNoteCLI(t *testing.T) {
	bin := buildBeanBinary(t)

	const (
		projectID = "proj_ledger"
		ownerTok  = "owner-token-012345678901234567890123456789"
		mainTok   = "main-token-0123456789012345678901234567890"
		workerTok = "worker-token-01234567890123456789012345678"
		bodyText  = "# 账本边界核验 🧪\r\n\r\n---\r\n月初归入本月，次月首日归入下月。  \r\n"
	)
	comp := domain.WorkflowExecuteCompletion{RunID: "run_export_01", WorkNote: bodyText}
	deliveryID, noteID := comp.EvidenceIDs()
	deliveryDigest := domain.Hash([]byte("accepted-delivery:" + deliveryID))
	validNote := domain.WorkflowWorkNote{
		ProjectID:      projectID,
		DeliveryID:     deliveryID,
		DeliveryDigest: deliveryDigest,
		NoteID:         noteID,
		RunID:          comp.RunID,
		Body:           bodyText,
		BodySHA:        domain.Hash([]byte(bodyText)),
	}

	var requests atomic.Int64
	var workNoteRequests atomic.Int64
	var tamperReply atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		auth := r.Header.Get("Authorization")
		role := ""
		switch auth {
		case "Bearer " + ownerTok:
			role = "owner"
		case "Bearer " + mainTok:
			role = "main"
		case "Bearer " + workerTok:
			role = "worker"
		default:
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "unauthorized"})
			return
		}

		switch r.URL.Path {
		case "/v1/projects/" + projectID + "/registration":
			if role != "owner" {
				w.WriteHeader(http.StatusForbidden)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": string(domain.Denied)})
				return
			}
			_ = json.NewEncoder(w).Encode(domain.Project{
				ID:            projectID,
				Name:          "Ledger",
				InitialCommit: strings.Repeat("a", 40),
			})
		case "/v2/projects/" + projectID + "/deliveries/" + deliveryID + "/work-note":
			workNoteRequests.Add(1)
			if role != "owner" && role != "main" {
				w.WriteHeader(http.StatusForbidden)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": string(domain.Denied)})
				return
			}
			if r.URL.Query().Get("delivery_digest") != deliveryDigest {
				w.WriteHeader(http.StatusNotFound)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": string(domain.Missing)})
				return
			}
			reply := validNote
			if tamperReply.Load() {
				reply.BodySHA = strings.Repeat("0", 64)
			}
			_ = json.NewEncoder(w).Encode(reply)
		default:
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": string(domain.Missing)})
		}
	}))
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")

	envFor := func(token string) []string {
		base := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME"), "BEAN_ADDR=" + addr}
		if token != "" {
			base = append(base, "BEAN_TOKEN="+token)
		}
		return base
	}

	vault := makeQBaseVaultFixture(t, true)

	// 1. Pre-network rejections: bad selectors, forbidden roots, symlink vault, symlink notes subdir -> 0 HTTP requests, 0 disk changes.
	vaultLink := filepath.Join(t.TempDir(), "vault-link")
	if err := os.Symlink(vault, vaultLink); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(vault, "projects/hijack/bean"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(vault, "works"), filepath.Join(vault, "projects/hijack/bean/notes")); err != nil {
		t.Fatal(err)
	}
	missingVault := filepath.Join(t.TempDir(), "missing-host-vault")

	localRejects := []struct {
		name string
		args []string
	}{
		{"bad_project", []string{"qbase", "export-work-note", "../bad", deliveryID, deliveryDigest, "--vault", vault, "--project-dir", "projects/ledger"}},
		{"bad_digest", []string{"qbase", "export-work-note", projectID, deliveryID, "short", "--vault", vault, "--project-dir", "projects/ledger"}},
		{"bad_name", []string{"qbase", "export-work-note", projectID, deliveryID, deliveryDigest, "--vault", vault, "--project-dir", "projects/ledger", "--name", "bad.txt"}},
		{"forbidden_raw", []string{"qbase", "export-work-note", projectID, deliveryID, deliveryDigest, "--vault", vault, "--project-dir", "raw/samples"}},
		{"forbidden_works", []string{"qbase", "export-work-note", projectID, deliveryID, deliveryDigest, "--vault", vault, "--project-dir", "works/book"}},
		{"forbidden_daily", []string{"qbase", "export-work-note", projectID, deliveryID, deliveryDigest, "--vault", vault, "--project-dir", "daily/2026"}},
		{"forbidden_inbox", []string{"qbase", "export-work-note", projectID, deliveryID, deliveryDigest, "--vault", vault, "--project-dir", "inbox/todo"}},
		{"forbidden_qbase", []string{"qbase", "export-work-note", projectID, deliveryID, deliveryDigest, "--vault", vault, "--project-dir", ".qbase/data"}},
		{"forbidden_blobs", []string{"qbase", "export-work-note", projectID, deliveryID, deliveryDigest, "--vault", vault, "--project-dir", "assets/blobs"}},
		{"forbidden_root", []string{"qbase", "export-work-note", projectID, deliveryID, deliveryDigest, "--vault", vault, "--project-dir", "."}},
		{"symlink_vault", []string{"qbase", "export-work-note", projectID, deliveryID, deliveryDigest, "--vault", vaultLink, "--project-dir", "projects/ledger"}},
		{"symlink_notes_subdir", []string{"qbase", "export-work-note", projectID, deliveryID, deliveryDigest, "--vault", vault, "--project-dir", "projects/hijack"}},
		{"missing_vault", []string{"qbase", "export-work-note", projectID, deliveryID, deliveryDigest, "--vault", missingVault, "--project-dir", "projects/ledger"}},
		{"duplicate_name", []string{"qbase", "export-work-note", projectID, deliveryID, deliveryDigest, "--vault", vault, "--project-dir", "projects/ledger", "--name", "a.md", "--name", "b.md"}},
	}
	for _, tc := range localRejects {
		t.Run("local_"+tc.name, func(t *testing.T) {
			before := requests.Load()
			out, errOut, err := runBeanWithEnv(bin, envFor(ownerTok), tc.args...)
			if err == nil {
				t.Fatalf("expected error for %s, got stdout=%q", tc.name, out)
			}
			if out != "" || strings.TrimSpace(errOut) == "" {
				t.Fatalf("bad output on failure for %s: stdout=%q stderr=%q", tc.name, out, errOut)
			}
			if requests.Load() != before {
				t.Fatalf("local rejection %s unexpectedly contacted control plane", tc.name)
			}
			if strings.Contains(errOut, vault) || strings.Contains(errOut, vaultLink) || strings.Contains(errOut, missingVault) {
				t.Fatalf("stderr leaked host path for %s: %q", tc.name, errOut)
			}
		})
	}

	// 2. Auth and control-plane rejections must leave projects/ledger/bean completely uncreated.
	// main token must be rejected at /registration and must not fetch work-note or touch vault.
	beforeWN := workNoteRequests.Load()
	if out, errOut, err := runBeanWithEnv(bin, envFor(mainTok),
		"qbase", "export-work-note", projectID, deliveryID, deliveryDigest,
		"--vault", vault, "--project-dir", "projects/ledger"); err == nil || out != "" || !strings.Contains(errOut, string(domain.Denied)) {
		t.Fatalf("main token export: err=%v stdout=%q stderr=%q", err, out, errOut)
	}
	if workNoteRequests.Load() != beforeWN {
		t.Fatalf("main token reached work-note endpoint despite owner-only gate")
	}

	// worker token, missing token, wrong digest, unknown project, tampered body_sha256.
	if out, _, err := runBeanWithEnv(bin, envFor(workerTok),
		"qbase", "export-work-note", projectID, deliveryID, deliveryDigest,
		"--vault", vault, "--project-dir", "projects/ledger"); err == nil || out != "" {
		t.Fatalf("worker token export unexpectedly succeeded: stdout=%q err=%v", out, err)
	}
	if out, _, err := runBeanWithEnv(bin, envFor(""),
		"qbase", "export-work-note", projectID, deliveryID, deliveryDigest,
		"--vault", vault, "--project-dir", "projects/ledger"); err == nil || out != "" {
		t.Fatalf("missing token export unexpectedly succeeded: stdout=%q err=%v", out, err)
	}
	if out, errOut, err := runBeanWithEnv(bin, envFor(ownerTok),
		"qbase", "export-work-note", projectID, deliveryID, strings.Repeat("f", 64),
		"--vault", vault, "--project-dir", "projects/ledger"); err == nil || out != "" || !strings.Contains(errOut, string(domain.Missing)) {
		t.Fatalf("wrong digest export: err=%v stdout=%q stderr=%q", err, out, errOut)
	}
	tamperReply.Store(true)
	if out, _, err := runBeanWithEnv(bin, envFor(ownerTok),
		"qbase", "export-work-note", projectID, deliveryID, deliveryDigest,
		"--vault", vault, "--project-dir", "projects/ledger"); err == nil || out != "" {
		t.Fatalf("tampered reply export unexpectedly succeeded: stdout=%q err=%v", out, err)
	}
	tamperReply.Store(false)

	if _, err := os.Lstat(filepath.Join(vault, "projects/ledger/bean")); !os.IsNotExist(err) {
		t.Fatalf("rejected export created projects/ledger/bean on disk: %v", err)
	}

	// 3. Normal owner export -> written, verified frontmatter + exact body bytes, zero host path leakage.
	stdout, stderr, err := runBeanWithEnv(bin, envFor(ownerTok),
		"qbase", "export-work-note", projectID, deliveryID, deliveryDigest,
		"--vault", vault, "--project-dir", "projects/ledger")
	if err != nil {
		t.Fatalf("owner export failed: %v\nstderr=%s", err, stderr)
	}
	if strings.Contains(stdout, vault) {
		t.Fatalf("export receipt leaked absolute host path: %s", stdout)
	}
	var r1 qbase.WorkNoteExportReceipt
	if err := json.Unmarshal([]byte(stdout), &r1); err != nil {
		t.Fatalf("invalid receipt JSON: %v\n%s", err, stdout)
	}
	wantRel := "projects/ledger/bean/notes/" + deliveryID + ".md"
	wantFileBytes, err := qbase.RenderWorkNoteMarkdown(validNote)
	if err != nil {
		t.Fatal(err)
	}
	if r1.Schema != qbase.WorkNoteExportSchema || r1.Protocol != qbase.ProtocolV0 ||
		r1.VaultName != "export-vault" || r1.ProjectID != projectID ||
		r1.DeliveryID != deliveryID || r1.DeliveryDigest != deliveryDigest ||
		r1.RunID != comp.RunID || r1.NoteID != noteID || r1.BodySHA256 != validNote.BodySHA ||
		r1.RelPath != wantRel || r1.FileSHA256 != domain.Hash(wantFileBytes) ||
		r1.State != "written" || r1.Fallback {
		t.Fatalf("unexpected export receipt: %+v", r1)
	}
	diskBytes, err := os.ReadFile(filepath.Join(vault, wantRel))
	if err != nil || !bytes.Equal(diskBytes, wantFileBytes) {
		t.Fatalf("exported disk bytes mismatch: err=%v", err)
	}

	// 4. Repeat export is idempotent.
	stdout2, stderr2, err := runBeanWithEnv(bin, envFor(ownerTok),
		"qbase", "export-work-note", projectID, deliveryID, deliveryDigest,
		"--vault", vault, "--project-dir", "projects/ledger")
	if err != nil {
		t.Fatalf("idempotent export failed: %v\nstderr=%s", err, stderr2)
	}
	var r2 qbase.WorkNoteExportReceipt
	if err := json.Unmarshal([]byte(stdout2), &r2); err != nil || r2.State != "existing" || r2.Fallback || r2.RelPath != wantRel {
		t.Fatalf("unexpected idempotent receipt: %+v err=%v", r2, err)
	}

	// 5. User edits exported file -> preserve user file, write deterministic fallback; second edit -> file_conflict.
	userEdit := []byte("# Personal Summary\n")
	if err := os.WriteFile(filepath.Join(vault, wantRel), userEdit, 0600); err != nil {
		t.Fatal(err)
	}
	stdout3, stderr3, err := runBeanWithEnv(bin, envFor(ownerTok),
		"qbase", "export-work-note", projectID, deliveryID, deliveryDigest,
		"--vault", vault, "--project-dir", "projects/ledger")
	if err != nil {
		t.Fatalf("fallback export failed: %v\nstderr=%s", err, stderr3)
	}
	var r3 qbase.WorkNoteExportReceipt
	if err := json.Unmarshal([]byte(stdout3), &r3); err != nil || !r3.Fallback || r3.State != "written" {
		t.Fatalf("unexpected fallback receipt: %+v err=%v", r3, err)
	}
	if got, _ := os.ReadFile(filepath.Join(vault, wantRel)); !bytes.Equal(got, userEdit) {
		t.Fatalf("user file was modified during fallback export")
	}

	if err := os.WriteFile(filepath.Join(vault, r3.RelPath), []byte("# Edited Backup\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if out4, errOut4, err := runBeanWithEnv(bin, envFor(ownerTok),
		"qbase", "export-work-note", projectID, deliveryID, deliveryDigest,
		"--vault", vault, "--project-dir", "projects/ledger"); err == nil || out4 != "" || !strings.Contains(errOut4, string(qbase.ErrFileConflict)) {
		t.Fatalf("double conflict export: err=%v stdout=%q stderr=%q", err, out4, errOut4)
	}

	// 6. Custom filename export into plain compatible directory via relative --vault path.
	plainParent := t.TempDir()
	plainVault := filepath.Join(plainParent, "plain-vault")
	if err := os.MkdirAll(filepath.Join(plainVault, "projects/ledger"), 0700); err != nil {
		t.Fatal(err)
	}
	relCmd := exec.Command(bin,
		"qbase", "export-work-note", projectID, deliveryID, deliveryDigest,
		"--vault", "./plain-vault", "--project-dir", "projects/ledger", "--name", "summary.md")
	relCmd.Dir = plainParent
	relCmd.Env = envFor(ownerTok)
	var relOut, relErr bytes.Buffer
	relCmd.Stdout = &relOut
	relCmd.Stderr = &relErr
	if err := relCmd.Run(); err != nil {
		t.Fatalf("plain relative export failed: %v\nstderr=%s", err, relErr.String())
	}
	if strings.Contains(relOut.String(), plainParent) {
		t.Fatalf("plain relative export leaked host path: %s", relOut.String())
	}
	var rPlain qbase.WorkNoteExportReceipt
	if err := json.Unmarshal(relOut.Bytes(), &rPlain); err != nil ||
		rPlain.Protocol != qbase.ProtocolPlain || rPlain.RelPath != "projects/ledger/bean/notes/summary.md" || rPlain.State != "written" {
		t.Fatalf("unexpected plain export receipt: %+v err=%v", rPlain, err)
	}
}

// TestQBaseExportWorkNotePostgres exercises the real PostgreSQL control plane,
// owner acceptance, role enforcement, and exclusive qbase export end-to-end.
func TestQBaseExportWorkNotePostgres(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	const projectID, harness = "qbase-export-pg", "fixture-qbase-harness"
	pool, err := pgxpool.New(ctx, f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	bootstrap := client.Client{Addr: f.addr, Token: f.owner}
	pairing, err := client.NewPairing("http://" + f.addr)
	if err != nil {
		t.Fatal(err)
	}
	envelope, err := bootstrap.PairDevice(ctx, "qbase-export-fixture", 300)
	if err != nil {
		t.Fatal(err)
	}
	session, err := pairing.Redeem(ctx, envelope)
	if err != nil {
		t.Fatal(err)
	}
	admitted := domain.WorkflowClaimScope{
		ProjectID: projectID, Device: session.Device, Generation: session.Generation,
		Harness: harness, Role: "developer", Kind: "execute",
	}
	legacyWorker := rand.Text() + rand.Text()
	h, err := control.NewWithWorkflowAdmission(&postgres.Store{Pool: pool}, f.owner, f.main, legacyWorker, nil, nil,
		func(scope domain.WorkflowClaimScope) bool { return scope == admitted })
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(h)
	defer server.Close()
	addr := strings.TrimPrefix(server.URL, "http://")

	owner := client.Client{Addr: addr, Token: f.owner}
	mainCli := client.Client{Addr: addr, Token: f.main}
	root, base := makeGitRepo(t, projectID, "", true)
	if err := os.WriteFile(filepath.Join(root, "guide.md"), []byte("# QBase export fixture\n"), 0600); err != nil {
		t.Fatal(err)
	}
	runGit(t, root, "add", "guide.md")
	patch := runGit(t, root, "diff", "--cached", "--binary") + "\n"

	if _, err := owner.RegisterProject(ctx, domain.ProjectRegistration{ProjectID: projectID, Name: projectID, InitialCommit: base}); err != nil {
		t.Fatal(err)
	}
	worker, err := client.NewDeviceClient(server.URL, session.Ticket)
	if err != nil {
		t.Fatal(err)
	}

	completeWith := func(acceptor, key, note string) domain.WorkflowCompletionReceipt {
		t.Helper()
		spec := domain.WorkflowPlanSpec{
			Goal: "Verify owner-accepted work-note export to qbase", BaseCommit: base, Acceptor: acceptor,
			Issues: []domain.WorkflowIssueSpec{{IssueKey: key, Title: key, Role: "developer", WritePaths: []string{"guide.md"}}},
		}
		p, err := mainCli.DraftWorkflowPlan(ctx, projectID, spec)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := owner.ApproveWorkflowPlan(ctx, projectID, p.Revision, p.Digest); err != nil {
			t.Fatal(err)
		}
		run, err := mainCli.DelegateWorkflowRun(ctx, projectID, domain.WorkflowRunRequest{
			Revision: p.Revision, Digest: p.Digest, IssueKey: key, IdempotencyKey: "queue-" + key,
		})
		if err != nil {
			t.Fatal(err)
		}
		claim, err := worker.ClaimWorkflowRun(ctx, projectID, domain.WorkflowClaimRequest{
			RunID: run.RunID, Revision: p.Revision, Digest: p.Digest, Harness: harness,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := worker.StartWorkflowExecute(ctx, projectID, domain.WorkflowStartRequest{
			RunID: run.RunID, Attempt: claim.Attempt, Revision: p.Revision, Digest: p.Digest, Harness: claim.Harness, BaseCommit: base,
		}); err != nil {
			t.Fatal(err)
		}
		out, err := worker.CompleteWorkflowExecute(ctx, domain.WorkflowExecuteCompletion{
			ProjectID: projectID, PlanRevision: p.Revision, PlanDigest: p.Digest,
			IssueID: run.IssueID, RunID: run.RunID, Attempt: claim.Attempt, CompletionKey: "done-" + key,
			WorkflowDeliveryEvidence: domain.WorkflowDeliveryEvidence{PatchText: patch, Summary: "Fixture", Checks: []domain.WorkflowCheckResult{}},
			WorkNote:                 note,
		})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}

	const noteBody = "# 已签收工作记录\r\n\r\n导出到 qbase 核对精确字节。\r\n"
	ownerDel := completeWith("owner", "export-ok", noteBody)
	vault := makeQBaseVaultFixture(t, true)
	prog, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	runExport := func(token, delID, delDigest string) (string, string, error) {
		return runBeanWithEnv(prog, []string{"BEAN_TEST_CLI=1", "BEAN_ADDR=" + addr, "BEAN_TOKEN=" + token},
			"qbase", "export-work-note", projectID, delID, delDigest,
			"--vault", vault, "--project-dir", "projects/ledger")
	}

	// Unaccepted delivery cannot be exported.
	if out, errOut, err := runExport(f.owner, ownerDel.DeliveryID, ownerDel.DeliveryDigest); err == nil || out != "" || !strings.Contains(errOut, string(domain.Missing)) {
		t.Fatalf("unaccepted export: err=%v stdout=%q stderr=%q", err, out, errOut)
	}

	// Owner accepts the delivery.
	if _, err := owner.AcceptWorkflowDelivery(ctx, projectID, ownerDel.DeliveryID, ownerDel.DeliveryDigest); err != nil {
		t.Fatal(err)
	}

	// Main-only accepted delivery still cannot be exported.
	mainDel := completeWith("main", "main-only", "Only accepted by main.\n")
	if _, err := mainCli.AcceptWorkflowDelivery(ctx, projectID, mainDel.DeliveryID, mainDel.DeliveryDigest); err != nil {
		t.Fatal(err)
	}
	if out, errOut, err := runExport(f.owner, mainDel.DeliveryID, mainDel.DeliveryDigest); err == nil || out != "" || !strings.Contains(errOut, string(domain.Missing)) {
		t.Fatalf("main-only accepted export: err=%v stdout=%q stderr=%q", err, out, errOut)
	}

	// Main and worker tokens are rejected even for the owner-accepted delivery.
	if out, errOut, err := runExport(f.main, ownerDel.DeliveryID, ownerDel.DeliveryDigest); err == nil || out != "" || !strings.Contains(errOut, string(domain.Denied)) {
		t.Fatalf("main token export: err=%v stdout=%q stderr=%q", err, out, errOut)
	}
	if out, errOut, err := runExport(legacyWorker, ownerDel.DeliveryID, ownerDel.DeliveryDigest); err == nil || out != "" || !strings.Contains(errOut, string(domain.Denied)) {
		t.Fatalf("worker token export: err=%v stdout=%q stderr=%q", err, out, errOut)
	}
	if _, err := os.Lstat(filepath.Join(vault, "projects/ledger/bean")); !os.IsNotExist(err) {
		t.Fatalf("rejected PG exports created output dir: %v", err)
	}

	snapshot := func() string {
		t.Helper()
		var state string
		err := pool.QueryRow(ctx, `SELECT jsonb_build_array(
			(SELECT jsonb_agg(to_jsonb(x) ORDER BY x.run_id) FROM bean_v2_runs x),
			(SELECT jsonb_agg(to_jsonb(x) ORDER BY x.issue_id) FROM bean_v2_issues x),
			(SELECT jsonb_agg(to_jsonb(x) ORDER BY x.delivery_id) FROM bean_v2_deliveries x),
			(SELECT jsonb_agg(to_jsonb(x) ORDER BY x.note_id) FROM bean_v2_work_notes x),
			(SELECT count(*) FROM bean_v2_notes), (SELECT count(*) FROM bean_v2_shared_notes),
			(SELECT count(*) FROM bean_v2_knowledge_reads))::text`).Scan(&state)
		if err != nil {
			t.Fatal(err)
		}
		return state
	}
	beforeDB := snapshot()

	// Owner exports successfully and idempotently without mutating PostgreSQL state.
	stdout, stderr, err := runExport(f.owner, ownerDel.DeliveryID, ownerDel.DeliveryDigest)
	if err != nil {
		t.Fatalf("owner PG export failed: %v\nstderr=%s", err, stderr)
	}
	var r1 qbase.WorkNoteExportReceipt
	if err := json.Unmarshal([]byte(stdout), &r1); err != nil {
		t.Fatalf("decode PG export receipt: %v\n%s", err, stdout)
	}
	if r1.State != "written" || r1.Fallback || r1.BodySHA256 != domain.Hash([]byte(noteBody)) {
		t.Fatalf("unexpected PG export receipt: %+v", r1)
	}
	disk, err := os.ReadFile(filepath.Join(vault, r1.RelPath))
	if err != nil || !strings.HasSuffix(string(disk), "\n---\n\n"+noteBody) {
		t.Fatalf("exported PG file mismatch: err=%v content=%q", err, disk)
	}

	stdout2, stderr2, err := runExport(f.owner, ownerDel.DeliveryID, ownerDel.DeliveryDigest)
	if err != nil {
		t.Fatalf("repeat PG export failed: %v\nstderr=%s", err, stderr2)
	}
	var r2 qbase.WorkNoteExportReceipt
	if err := json.Unmarshal([]byte(stdout2), &r2); err != nil || r2.State != "existing" || r2.Fallback {
		t.Fatalf("unexpected repeat PG receipt: %+v err=%v", r2, err)
	}

	if afterDB := snapshot(); afterDB != beforeDB {
		t.Fatalf("read-only qbase export mutated PostgreSQL workflow tables")
	}
}
