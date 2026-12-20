//go:build linux || darwin

package main

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/control"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/store/postgres"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestRD03AcceptedWorkflowWorkNoteHTTP(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	const projectID, otherID, harness = "accepted-notes", "other-notes", "fixture-note-harness"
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
	envelope, err := bootstrap.PairDevice(ctx, "work-note-fixture", 300)
	if err != nil {
		t.Fatal(err)
	}
	session, err := pairing.Redeem(ctx, envelope)
	if err != nil {
		t.Fatal(err)
	}
	admitted := domain.WorkflowClaimScope{ProjectID: projectID, Device: session.Device, Generation: session.Generation,
		Harness: harness, Role: "developer", Kind: "execute"}
	legacyToken := rand.Text() + rand.Text()
	h, err := control.NewWithWorkflowAdmission(&postgres.Store{Pool: pool}, f.owner, f.main, legacyToken, nil, nil,
		func(scope domain.WorkflowClaimScope) bool { return scope == admitted })
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(h)
	defer server.Close()
	addr := strings.TrimPrefix(server.URL, "http://")
	owner := client.Client{Addr: addr, Token: f.owner}
	main := client.Client{Addr: addr, Token: f.main}
	root, base := makeGitRepo(t, projectID, "", true)
	if err := os.WriteFile(filepath.Join(root, "guide.md"), []byte("# Fixture guide\n"), 0600); err != nil {
		t.Fatal(err)
	}
	runGit(t, root, "add", "guide.md")
	patch := runGit(t, root, "diff", "--cached", "--binary") + "\n"

	for _, id := range []string{projectID, otherID} {
		if _, err := owner.RegisterProject(ctx, domain.ProjectRegistration{ProjectID: id, Name: id, InitialCommit: base}); err != nil {
			t.Fatal(err)
		}
	}
	worker, err := client.NewDeviceClient(server.URL, session.Ticket)
	if err != nil {
		t.Fatal(err)
	}
	newPlan := func(acceptor string, keys ...string) domain.WorkflowPlan {
		t.Helper()
		spec := domain.WorkflowPlanSpec{Goal: "Exercise a precisely bounded work note", BaseCommit: base, Acceptor: acceptor}
		for _, key := range keys {
			issue := domain.WorkflowIssueSpec{IssueKey: key, Title: key, Role: "developer"}
			if key != "empty" {
				issue.WritePaths = []string{"guide.md"}
			}
			spec.Issues = append(spec.Issues, issue)
		}
		p, err := main.DraftWorkflowPlan(ctx, projectID, spec)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := owner.ApproveWorkflowPlan(ctx, projectID, p.Revision, p.Digest); err != nil {
			t.Fatal(err)
		}
		return p
	}
	complete := func(p domain.WorkflowPlan, key, note string) domain.WorkflowCompletionReceipt {
		t.Helper()
		run, err := main.DelegateWorkflowRun(ctx, projectID, domain.WorkflowRunRequest{
			Revision: p.Revision, Digest: p.Digest, IssueKey: key, IdempotencyKey: "queue-note",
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
		diff := patch
		if key == "empty" {
			diff = ""
		}
		out, err := worker.CompleteWorkflowExecute(ctx, domain.WorkflowExecuteCompletion{
			ProjectID: projectID, PlanRevision: p.Revision, PlanDigest: p.Digest,
			IssueID: run.IssueID, RunID: run.RunID, Attempt: claim.Attempt, CompletionKey: "finish-note",
			WorkflowDeliveryEvidence: domain.WorkflowDeliveryEvidence{PatchText: diff, Summary: "Fixture", Checks: []domain.WorkflowCheckResult{}},
			WorkNote:                 note,
		})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	p := newPlan("owner", "guide", "empty")
	const content = "# 人工已签收 🧪\r\n\r\n 保留首尾空格  \r\n"
	got := complete(p, "guide", content)
	empty := complete(p, "empty", "")
	noNote := func(c client.Client, project, id, digest string, want error) {
		t.Helper()
		if n, err := c.AcceptedWorkflowWorkNote(ctx, project, id, digest); !errors.Is(err, want) || n != (domain.WorkflowWorkNote{}) {
			t.Fatalf("read without authorization/evidence: %+v (%v), want %v", n, err, want)
		}
	}
	sign := func(c client.Client, v domain.WorkflowCompletionReceipt) {
		t.Helper()
		if _, err := c.AcceptWorkflowDelivery(ctx, projectID, v.DeliveryID, v.DeliveryDigest); err != nil {
			t.Fatal(err)
		}
	}
	noNote(main, projectID, got.DeliveryID, got.DeliveryDigest, domain.Missing)
	noNote(owner, projectID, got.DeliveryID, got.DeliveryDigest, domain.Missing)
	sign(owner, got)
	sign(owner, empty)
	noNote(main, projectID, empty.DeliveryID, empty.DeliveryDigest, domain.Missing)
	want := domain.WorkflowWorkNote{ProjectID: projectID, DeliveryID: got.DeliveryID, DeliveryDigest: got.DeliveryDigest,
		NoteID: got.WorkNoteID, RunID: got.RunID, Body: content, BodySHA: domain.Hash([]byte(content))}
	read := func(c client.Client) {
		t.Helper()
		if n, err := c.AcceptedWorkflowWorkNote(ctx, projectID, got.DeliveryID, got.DeliveryDigest); err != nil || n != want {
			t.Fatalf("exact worker note: %+v (%v), want %+v", n, err, want)
		}
	}
	read(owner)
	read(main)
	noNote(main, otherID, got.DeliveryID, got.DeliveryDigest, domain.Missing)
	noNote(main, projectID, got.DeliveryID, strings.Repeat("f", 64), domain.Missing)
	noNote(main, projectID, got.DeliveryID, "", domain.Invalid)
	noNote(client.Client{Addr: addr, Token: legacyToken}, projectID, got.DeliveryID, got.DeliveryDigest, domain.Denied)
	path := server.URL + "/v2/projects/" + projectID + "/deliveries/" + got.DeliveryID + "/work-note"
	query := "?delivery_digest=" + got.DeliveryDigest
	rawStatus := func(suffix, auth string, status int) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, path+suffix, nil)
		if err != nil {
			t.Fatal(err)
		}
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		data, err := io.ReadAll(res.Body)
		if err != nil || res.StatusCode != status || strings.Contains(string(data), "人工已签收") {
			t.Fatalf("unexpected HTTP status or disclosure: %d (%v), want %d", res.StatusCode, err, status)
		}
	}
	rawStatus(query, "Device "+session.Ticket, 403)
	rawStatus(query, "", 401)
	rawStatus("", "Bearer "+f.main, 400)
	rawStatus(query+"&delivery_digest="+got.DeliveryDigest, "Bearer "+f.main, 400)
	rawStatus(query+"&latest=true", "Bearer "+f.main, 400)
	rawStatus(query+"%", "Bearer "+f.main, 400)

	otherPlan := newPlan("main", "elsewhere")
	mainAccepted := complete(otherPlan, "elsewhere", "Not signed by the owner.\n")
	sign(main, mainAccepted)
	noNote(main, projectID, mainAccepted.DeliveryID, mainAccepted.DeliveryDigest, domain.Missing)
	read(main) // Exact owner acceptance survives superseding the plan.

	newToken := rand.Text() + rand.Text()
	if _, err := owner.Call(ctx, http.MethodPost, "/v1/threads/ledger/main",
		domain.MainHandoff{ExpectedEpoch: 1, Name: "next-fixture-main", Digest: domain.Hash([]byte(newToken))}); err != nil {
		t.Fatal(err)
	}
	rawStatus(query, "Bearer "+f.main, 401)
	next := client.Client{Addr: addr, Token: newToken}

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
	before := snapshot()
	read(next)
	read(next)
	noNote(next, otherID, got.DeliveryID, got.DeliveryDigest, domain.Missing)

	// The terminal command writes the exact body bytes and rejects invalid selectors locally.
	prog, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cli := exec.CommandContext(ctx, prog, "work-note", "accepted", projectID, got.DeliveryID, got.DeliveryDigest)
	cli.Env = []string{"BEAN_TEST_CLI=1", "BEAN_ADDR=" + addr, "BEAN_TOKEN=" + newToken}
	cliOut, err := cli.Output()
	if err != nil || string(cliOut) != content {
		t.Fatalf("accepted work-note CLI: %q (%v), want %q", cliOut, err, content)
	}
	for _, args := range [][]string{
		{"accepted", projectID, got.DeliveryID, strings.Repeat("f", 63)},
		{"accepted", projectID, got.DeliveryID, ""},
		{"accepted", "../" + projectID, got.DeliveryID, got.DeliveryDigest},
	} {
		var sink bytes.Buffer
		if err := workNotes(ctx, next, args, nil, &sink); !errors.Is(err, domain.Invalid) || sink.Len() != 0 {
			t.Fatalf("invalid CLI selector %q: %q (%v), want Invalid and empty output", args, sink.String(), err)
		}
	}
	var missingOut bytes.Buffer
	if err := workNotes(ctx, next, []string{"accepted", projectID, got.DeliveryID, strings.Repeat("f", 64)}, nil, &missingOut); !errors.Is(err, domain.Missing) || missingOut.Len() != 0 {
		t.Fatalf("unknown delivery digest: %q (%v), want Missing and empty output", missingOut.String(), err)
	}

	// The MCP tool reads the same exact version for the current main only.
	mcpArgs := `{"project_id":"` + projectID + `","delivery_id":"` + got.DeliveryID + `","delivery_digest":"` + got.DeliveryDigest + `"}`
	mcpReplies := runMCP(t, addr, newToken, mcpInitialize, workflowWorkNoteFrame(mcpArgs))
	if len(mcpReplies) != 2 {
		t.Fatalf("unexpected MCP reply frames: %+v", mcpReplies)
	}
	mcpGot := mcpReplies[1].check(t, "")
	rawWant, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	var expected map[string]any
	if err := json.Unmarshal(rawWant, &expected); err != nil || !reflect.DeepEqual(mcpGot, expected) {
		t.Fatalf("MCP accepted work note: %+v, want %+v (%v)", mcpGot, expected, err)
	}
	runMCP(t, addr, f.main, mcpInitialize, workflowWorkNoteFrame(mcpArgs))[1].check(t, "unauthenticated")

	if after := snapshot(); after != before {
		t.Fatal("lookup changed workflow, note or sharing state")
	}
	// Direct database mutation is only a fixture: production API cannot edit a completion.
	if _, err := pool.Exec(ctx, "UPDATE bean_v2_work_notes SET body='changed bytes' WHERE note_id=$1", got.WorkNoteID); err != nil {
		t.Fatal(err)
	}
	noNote(next, projectID, got.DeliveryID, got.DeliveryDigest, domain.BadArtifact)
	if _, err := pool.Exec(ctx, "DELETE FROM bean_v2_work_notes WHERE note_id=$1", got.WorkNoteID); err != nil {
		t.Fatal(err)
	}
	noNote(next, projectID, got.DeliveryID, got.DeliveryDigest, domain.BadArtifact)
}
