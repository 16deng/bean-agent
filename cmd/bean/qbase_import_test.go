//go:build linux || darwin

package main

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/control"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/store/postgres"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestQBaseImportNoteCLI(t *testing.T) {
	bin := buildBeanBinary(t)

	const (
		projectID = "proj_ledger"
		ownerTok  = "owner-import-token-01234567890123456789012"
		mainTok   = "main-import-token-012345678901234567890123"
		workerTok = "worker-import-token-0123456789012345678901"
	)

	var mu sync.Mutex
	type storedNote struct {
		content []byte
		origin  domain.WorkflowNoteQBaseOrigin
	}
	notes := map[string][]storedNote{}
	var requests atomic.Int64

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

		prefix := "/v2/projects/" + projectID + "/notes/"
		if !strings.HasPrefix(r.URL.Path, prefix) {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": string(domain.Missing)})
			return
		}
		rest := strings.TrimPrefix(r.URL.Path, prefix)

		if r.Method == http.MethodPut && strings.HasSuffix(rest, "/qbase-import") {
			if role != "owner" {
				w.WriteHeader(http.StatusForbidden)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": string(domain.Denied)})
				return
			}
			alias := strings.TrimSuffix(rest, "/qbase-import")
			var req domain.WorkflowQBaseNoteImport
			dec := json.NewDecoder(r.Body)
			dec.DisallowUnknownFields()
			if err := dec.Decode(&req); err != nil || req.Validate(alias) != nil {
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": string(domain.Invalid)})
				return
			}
			mu.Lock()
			defer mu.Unlock()
			versions := notes[alias]
			if len(versions) != *req.Expected {
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": string(domain.Stale)})
				return
			}
			origin := domain.WorkflowNoteQBaseOrigin{
				ProjectMarkdownReceipt: domain.ProjectMarkdownReceipt{
					Alias:   alias,
					Version: len(versions) + 1,
					Digest:  req.Digest,
				},
				Source: req.Source,
			}
			notes[alias] = append(versions, storedNote{content: append([]byte(nil), req.Content...), origin: origin})
			_ = json.NewEncoder(w).Encode(origin)
			return
		}

		if r.Method == http.MethodGet && strings.HasSuffix(rest, "/qbase-source") {
			if role != "owner" && role != "main" {
				w.WriteHeader(http.StatusForbidden)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": string(domain.Denied)})
				return
			}
			parts := strings.Split(rest, "/")
			if len(parts) != 4 || parts[1] != "versions" || parts[3] != "qbase-source" {
				w.WriteHeader(http.StatusNotFound)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": string(domain.Missing)})
				return
			}
			ver, err := strconv.Atoi(parts[2])
			if err != nil || ver < 1 {
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": string(domain.Invalid)})
				return
			}
			mu.Lock()
			defer mu.Unlock()
			versions := notes[parts[0]]
			if ver > len(versions) {
				w.WriteHeader(http.StatusNotFound)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": string(domain.Missing)})
				return
			}
			_ = json.NewEncoder(w).Encode(versions[ver-1].origin)
			return
		}

		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": string(domain.Missing)})
	}))
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")

	envFor := func(token string) []string {
		env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME"), "BEAN_ADDR=" + addr}
		if token != "" {
			env = append(env, "BEAN_TOKEN="+token)
		}
		return env
	}

	vault := makeQBaseVaultFixture(t, true)
	ruleBytes := []byte("# 月度账本规则\n\n采用 Asia/Shanghai 时区。\n")
	if err := os.WriteFile(filepath.Join(vault, "wiki/rule.md"), ruleBytes, 0600); err != nil {
		t.Fatal(err)
	}
	bigBytes := []byte("# 长手册\n\n" + strings.Repeat("甲乙丙", 1000) + "\n")
	if err := os.WriteFile(filepath.Join(vault, "wiki/big.md"), bigBytes, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(vault, "works/private.md"), filepath.Join(vault, "wiki/sym.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(vault, "works/private.md"), filepath.Join(vault, "wiki/hard.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(vault, "projects/ledger/bean/notes"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(vault, "projects/ledger/bean/notes/out.md"), []byte("# Generated\n"), 0600); err != nil {
		t.Fatal(err)
	}
	missingVault := filepath.Join(t.TempDir(), "missing-import-vault")

	// 1. Local rejections must send 0 HTTP requests and leak no host absolute paths.
	localRejects := []struct {
		name string
		args []string
	}{
		{"forbidden_works", []string{"qbase", "import-note", projectID, "rules", "0", "--vault", vault, "--path", "works/private.md"}},
		{"forbidden_qbase", []string{"qbase", "import-note", projectID, "rules", "0", "--vault", vault, "--path", ".qbase/config.yaml"}},
		{"symlink_source", []string{"qbase", "import-note", projectID, "rules", "0", "--vault", vault, "--path", "wiki/sym.md"}},
		{"hardlink_source", []string{"qbase", "import-note", projectID, "rules", "0", "--vault", vault, "--path", "wiki/hard.md"}},
		{"inside_output_dir", []string{"qbase", "import-note", projectID, "rules", "0", "--vault", vault, "--path", "projects/ledger/bean/notes/out.md", "--project-dir", "projects/ledger"}},
		{"oversize_without_range", []string{"qbase", "import-note", projectID, "big", "0", "--vault", vault, "--path", "wiki/big.md"}},
		{"mid_utf8_rune_slice", []string{"qbase", "import-note", projectID, "big", "0", "--vault", vault, "--path", "wiki/big.md", "--start", "3", "--end", "12"}},
		{"start_without_end", []string{"qbase", "import-note", projectID, "big", "0", "--vault", vault, "--path", "wiki/big.md", "--start", "0"}},
		{"bad_expected_version", []string{"qbase", "import-note", projectID, "rules", "-1", "--vault", vault, "--path", "wiki/rule.md"}},
		{"missing_vault", []string{"qbase", "import-note", projectID, "rules", "0", "--vault", missingVault, "--path", "wiki/rule.md"}},
		{"note_source_version_zero", []string{"qbase", "note-source", projectID, "rules", "0"}},
	}
	for _, tc := range localRejects {
		t.Run("local_"+tc.name, func(t *testing.T) {
			before := requests.Load()
			out, errOut, err := runBeanWithEnv(bin, envFor(ownerTok), tc.args...)
			if err == nil || out != "" || strings.TrimSpace(errOut) == "" {
				t.Fatalf("%s: err=%v stdout=%q stderr=%q", tc.name, err, out, errOut)
			}
			if requests.Load() != before {
				t.Fatalf("%s unexpectedly contacted control plane", tc.name)
			}
			if strings.Contains(errOut, vault) || strings.Contains(errOut, missingVault) {
				t.Fatalf("%s leaked host path in stderr: %q", tc.name, errOut)
			}
		})
	}

	// 2. Non-owner tokens denied by control plane.
	for _, tok := range []string{mainTok, workerTok, ""} {
		if out, _, err := runBeanWithEnv(bin, envFor(tok),
			"qbase", "import-note", projectID, "rules", "0",
			"--vault", vault, "--path", "wiki/rule.md"); err == nil || out != "" {
			t.Fatalf("non-owner import unexpectedly succeeded: stdout=%q err=%v", out, err)
		}
	}

	// 3. Owner imports whole file cleanly and verifies sanitized receipt + note-source readback.
	stdout, stderr, err := runBeanWithEnv(bin, envFor(ownerTok),
		"qbase", "import-note", projectID, "rules", "0",
		"--vault", vault, "--path", "wiki/rule.md")
	if err != nil {
		t.Fatalf("owner whole import failed: %v\nstderr=%s", err, stderr)
	}
	if strings.Contains(stdout, vault) {
		t.Fatalf("import receipt leaked host vault path: %s", stdout)
	}
	var origin domain.WorkflowNoteQBaseOrigin
	if err := json.Unmarshal([]byte(stdout), &origin); err != nil {
		t.Fatalf("decode import receipt: %v\n%s", err, stdout)
	}
	if origin.Alias != "rules" || origin.Version != 1 || origin.Digest != domain.Hash(ruleBytes) ||
		origin.Source.Kind != domain.QBaseFileSourceKind || origin.Source.VaultName != "export-vault" ||
		origin.Source.RelPath != "wiki/rule.md" || origin.Source.SourceSHA256 != domain.Hash(ruleBytes) ||
		origin.Source.RangeBytes != nil {
		t.Fatalf("unexpected import receipt: %+v", origin)
	}

	// Stale expected_version rejected.
	if out, errOut, err := runBeanWithEnv(bin, envFor(ownerTok),
		"qbase", "import-note", projectID, "rules", "0",
		"--vault", vault, "--path", "wiki/rule.md"); err == nil || out != "" || !strings.Contains(errOut, string(domain.Stale)) {
		t.Fatalf("stale expected version: err=%v stdout=%q stderr=%q", err, out, errOut)
	}

	// 4. Owner imports valid UTF-8 slice of >8KB file and queries it back via note-source.
	sliceEnd := len("# 长手册\n\n") + len("甲乙丙")*4
	stdoutSlice, stderrSlice, err := runBeanWithEnv(bin, envFor(ownerTok),
		"qbase", "import-note", projectID, "big", "0",
		"--vault", vault, "--path", "wiki/big.md",
		"--start", "0", "--end", strconv.Itoa(sliceEnd))
	if err != nil {
		t.Fatalf("sliced import failed: %v\nstderr=%s", err, stderrSlice)
	}
	var slicedOrigin domain.WorkflowNoteQBaseOrigin
	if err := json.Unmarshal([]byte(stdoutSlice), &slicedOrigin); err != nil {
		t.Fatalf("decode sliced receipt: %v\n%s", err, stdoutSlice)
	}
	if slicedOrigin.Version != 1 || slicedOrigin.Digest != domain.Hash(bigBytes[:sliceEnd]) ||
		slicedOrigin.Source.SourceSHA256 != domain.Hash(bigBytes) ||
		slicedOrigin.Source.RangeBytes == nil || *slicedOrigin.Source.RangeBytes != (domain.QBaseByteRange{0, sliceEnd}) {
		t.Fatalf("unexpected sliced origin: %+v", slicedOrigin)
	}

	srcOut, srcErr, err := runBeanWithEnv(bin, envFor(ownerTok), "qbase", "note-source", projectID, "big", "1")
	if err != nil {
		t.Fatalf("note-source failed: %v\nstderr=%s", err, srcErr)
	}
	var readBack domain.WorkflowNoteQBaseOrigin
	if err := json.Unmarshal([]byte(srcOut), &readBack); err != nil ||
		readBack.Digest != slicedOrigin.Digest || readBack.Source.SourceSHA256 != slicedOrigin.Source.SourceSHA256 {
		t.Fatalf("note-source mismatch: %+v err=%v", readBack, err)
	}

	// Original vault files remain untouched.
	if got, _ := os.ReadFile(filepath.Join(vault, "wiki/rule.md")); !bytes.Equal(got, ruleBytes) {
		t.Fatalf("import altered original vault file")
	}
}

// TestQBaseImportNotePostgres verifies end-to-end frozen import into PostgreSQL,
// isolation before plan approval, immutability after vault edits, and Worker budgeted read.
func TestQBaseImportNotePostgres(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	const projectID, harness = "qbase-import-pg", "fixture-qbase-import-harness"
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
	envelope, err := bootstrap.PairDevice(ctx, "qbase-import-worker", 300)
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
	worker, err := client.NewDeviceClient(server.URL, session.Ticket)
	if err != nil {
		t.Fatal(err)
	}
	_, base := makeGitRepo(t, projectID, "", true)
	if _, err := owner.RegisterProject(ctx, domain.ProjectRegistration{ProjectID: projectID, Name: projectID, InitialCommit: base}); err != nil {
		t.Fatal(err)
	}

	vault := makeQBaseVaultFixture(t, true)
	const (
		titleLine   = "# 账本月度规则\n"
		summaryLine = "所有结算边界固定采用 Asia/Shanghai 时区。\n"
		fullNote    = titleLine + "\n" + summaryLine + "\n仅授权后读取的详细正文。\n"
	)
	ruleFile := filepath.Join(vault, "wiki/month-rules.md")
	if err := os.WriteFile(ruleFile, []byte(fullNote), 0600); err != nil {
		t.Fatal(err)
	}

	prog, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	runCLI := func(token string, args ...string) (string, string, error) {
		return runBeanWithEnv(prog, []string{"BEAN_TEST_CLI=1", "BEAN_ADDR=" + addr, "BEAN_TOKEN=" + token}, args...)
	}

	// Main cannot import.
	if out, errOut, err := runCLI(f.main, "qbase", "import-note", projectID, "rules", "0", "--vault", vault, "--path", "wiki/month-rules.md"); err == nil || out != "" || !strings.Contains(errOut, string(domain.Denied)) {
		t.Fatalf("main import: err=%v stdout=%q stderr=%q", err, out, errOut)
	}

	// Owner imports v1.
	stdout, stderr, err := runCLI(f.owner, "qbase", "import-note", projectID, "rules", "0", "--vault", vault, "--path", "wiki/month-rules.md")
	if err != nil {
		t.Fatalf("owner PG import failed: %v\nstderr=%s", err, stderr)
	}
	var imported domain.WorkflowNoteQBaseOrigin
	if err := json.Unmarshal([]byte(stdout), &imported); err != nil {
		t.Fatalf("decode PG import receipt: %v\n%s", err, stdout)
	}
	if imported.Version != 1 || imported.Digest != domain.Hash([]byte(fullNote)) || imported.Source.RelPath != "wiki/month-rules.md" {
		t.Fatalf("unexpected PG import receipt: %+v", imported)
	}

	// Verify stored source_json contains sanitized metadata and never the host vault path.
	var storedSource string
	if err := pool.QueryRow(ctx, `SELECT source_json::text FROM bean_v2_notes WHERE project_id=$1 AND alias='rules' AND version=1`, projectID).Scan(&storedSource); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(storedSource, vault) || !strings.Contains(storedSource, `"qbase_file"`) {
		t.Fatalf("unexpected stored source_json: %s", storedSource)
	}

	// Mutating the local vault file does not alter the frozen PostgreSQL version.
	if err := os.WriteFile(ruleFile, []byte("# Later Edited Version\n"), 0600); err != nil {
		t.Fatal(err)
	}
	saved, err := owner.WorkflowNote(ctx, projectID, "rules", 1)
	if err != nil || string(saved.Content) != fullNote {
		t.Fatalf("frozen note changed after vault edit: %q (%v)", saved.Content, err)
	}

	// Before approval: main cannot search or inspect qbase source.
	if idx, err := mainCli.SearchWorkflowNotes(ctx, projectID, domain.ProjectMarkdownSearch{}); err != nil || len(idx.Entries) != 0 {
		t.Fatalf("unapproved main search saw entries: %+v (%v)", idx, err)
	}
	if out, errOut, err := runCLI(f.main, "qbase", "note-source", projectID, "rules", "1"); err == nil || out != "" || !strings.Contains(errOut, string(domain.Denied)) {
		t.Fatalf("unapproved main note-source: err=%v stdout=%q stderr=%q", err, out, errOut)
	}

	// Draft & approve a V2 plan selecting the frozen qbase note; worker reads approved summary layer.
	plan, err := mainCli.DraftWorkflowPlan(ctx, projectID, domain.WorkflowPlanSpec{
		Goal: "Apply frozen qbase rule", BaseCommit: base, Acceptor: "owner",
		Issues: []domain.WorkflowIssueSpec{{
			IssueKey: "apply-rule", Title: "Apply rule", Role: "developer", WritePaths: []string{"README.md"},
			KnowledgeManifest: &domain.KnowledgeManifest{
				BudgetBytes: len(titleLine) + len(summaryLine),
				Entries: []domain.KnowledgeEntry{{
					KnowledgeChoice: domain.KnowledgeChoice{
						ProjectMarkdownReceipt: imported.ProjectMarkdownReceipt,
						Reason:                 "Check month boundaries",
					},
					TitleHash:   domain.Hash([]byte(titleLine)),
					SummaryHash: domain.Hash([]byte(summaryLine)),
				}},
			},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := owner.ApproveWorkflowPlan(ctx, projectID, plan.Revision, plan.Digest); err != nil {
		t.Fatal(err)
	}

	// After approval: main can read qbase source via CLI.
	mainSrcOut, mainSrcErr, err := runCLI(f.main, "qbase", "note-source", projectID, "rules", "1")
	if err != nil {
		t.Fatalf("approved main note-source failed: %v\nstderr=%s", err, mainSrcErr)
	}
	var mainOrigin domain.WorkflowNoteQBaseOrigin
	if err := json.Unmarshal([]byte(mainSrcOut), &mainOrigin); err != nil || mainOrigin.Source.RelPath != "wiki/month-rules.md" {
		t.Fatalf("unexpected approved main note-source: %+v err=%v", mainOrigin, err)
	}

	// Worker claims & starts the Run, then reads the frozen summary bytes (untouched by later vault edit).
	run, err := mainCli.DelegateWorkflowRun(ctx, projectID, domain.WorkflowRunRequest{
		Revision: plan.Revision, Digest: plan.Digest, IssueKey: "apply-rule", IdempotencyKey: "qbase-import-run",
	})
	if err != nil {
		t.Fatal(err)
	}
	claim, err := worker.ClaimWorkflowRun(ctx, projectID, domain.WorkflowClaimRequest{
		RunID: run.RunID, Revision: plan.Revision, Digest: plan.Digest, Harness: harness,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := worker.StartWorkflowExecute(ctx, projectID, domain.WorkflowStartRequest{
		RunID: run.RunID, Attempt: claim.Attempt, Revision: plan.Revision, Digest: plan.Digest, Harness: claim.Harness, BaseCommit: base,
	}); err != nil {
		t.Fatal(err)
	}
	layer, err := worker.ReadWorkflowKnowledgeLayer(ctx, domain.WorkflowKnowledgeRequest{
		ProjectID: projectID, PlanRevision: plan.Revision, PlanDigest: plan.Digest,
		IssueID: run.IssueID, RunID: run.RunID, Attempt: claim.Attempt,
		Note: imported.ProjectMarkdownReceipt, Level: "summary",
	})
	if err != nil || layer.Text != summaryLine || layer.LayerHash != domain.Hash([]byte(summaryLine)) {
		t.Fatalf("worker knowledge layer = (%+v, %v), want %q", layer, err, summaryLine)
	}
}
