package main

import (
	"context"
	"errors"
	"io"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/control"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/store/postgres"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/sys/unix"
)

type muxAcceptanceFixture struct {
	f        *fixture
	repo     string
	owner    client.Client
	plan     domain.WorkflowPlan
	delivery domain.WorkflowDelivery
	db       *pgxpool.Pool
}

func (x *muxAcceptanceFixture) args() []string {
	return []string{"mux", "--plan-revision", strconv.Itoa(x.plan.Revision), "--delivery-id", x.delivery.DeliveryID, "--accept"}
}

func newMuxAcceptanceFixture(t *testing.T) *muxAcceptanceFixture {
	t.Helper()
	ctx := t.Context()
	f := setup(t)
	repo, base := makeGitRepo(t, "mux-accept", "", true)
	id := registerMuxFixtureProject(t, f, repo).ID
	owner := client.Client{Addr: f.addr, Token: f.owner}
	main := client.Client{Addr: f.addr, Token: f.main}
	check := []string{"git", "diff", "--check"}
	draft, err := main.DraftWorkflowPlan(ctx, id, domain.WorkflowPlanSpec{
		Goal: "Update the README", BaseCommit: base, Acceptor: "owner",
		Issues: []domain.WorkflowIssueSpec{{
			IssueKey: "doc", Title: "Update heading", Role: "developer",
			WritePaths: []string{"README.md"}, ChecksResolved: domain.WorkflowChecks{check},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	plan, err := owner.ApproveWorkflowPlan(ctx, id, draft.Revision, draft.Digest)
	if err != nil {
		t.Fatal(err)
	}
	run, err := main.DelegateWorkflowRun(ctx, id, domain.WorkflowRunRequest{
		Revision: plan.Revision, Digest: plan.Digest, IssueKey: "doc", IdempotencyKey: "dispatch-doc",
	})
	if err != nil {
		t.Fatal(err)
	}
	code, err := owner.PairDevice(ctx, "mux-fixture", 300)
	if err != nil {
		t.Fatal(err)
	}
	pairing, err := client.NewPairing("http://" + f.addr)
	if err != nil {
		t.Fatal(err)
	}
	session, err := pairing.Redeem(ctx, code)
	if err != nil {
		t.Fatal(err)
	}

	// Only the fixture's Device endpoint admits this one fixed Harness profile.
	// The operator uses the ordinary bean serve process and the same database.
	db, err := pgxpool.New(ctx, f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	profile := domain.WorkflowClaimScope{
		ProjectID: id, Device: session.Device, Generation: session.Generation, Harness: "fixed-git", Role: "developer", Kind: "execute",
	}
	handler, err := control.NewWithWorkflowAdmission(&postgres.Store{Pool: db}, f.owner, f.main, "", nil, nil,
		func(scope domain.WorkflowClaimScope) bool { return scope == profile })
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	defer server.Close()
	worker, err := client.NewDeviceClient(server.URL, session.Ticket)
	if err != nil {
		t.Fatal(err)
	}
	claim, err := worker.ClaimWorkflowRun(ctx, id, domain.WorkflowClaimRequest{
		RunID: run.RunID, Revision: plan.Revision, Digest: plan.Digest, Harness: profile.Harness,
	})
	if err != nil || claim.IssueID != run.IssueID || claim.Attempt != run.Attempt || claim.BaseCommit != base {
		t.Fatalf("claim: %+v (%v)", claim, err)
	}
	start, err := worker.StartWorkflowExecute(ctx, id, domain.WorkflowStartRequest{
		RunID: claim.RunID, Attempt: claim.Attempt, Revision: plan.Revision, Digest: plan.Digest,
		Harness: claim.Harness, BaseCommit: claim.BaseCommit,
	})
	if err != nil || start.Status != "running" || start.IssueID != run.IssueID {
		t.Fatalf("start: %+v (%v)", start, err)
	}

	// A fixed edit and a real Git check, with no model or physical worker.
	work := filepath.Join(t.TempDir(), "worker")
	runGit(t, repo, "worktree", "add", "--detach", work, start.BaseCommit)
	if err := os.WriteFile(filepath.Join(work, "README.md"), []byte("# Delivered heading\n"), 0644); err != nil {
		t.Fatal(err)
	}
	output := runGit(t, work, check[1:]...)
	patch := runGit(t, work, "diff", "--binary", "--full-index", "--no-ext-diff") + "\n"
	runGit(t, repo, "worktree", "remove", "--force", work)
	request := domain.WorkflowExecuteCompletion{
		ProjectID: id, PlanRevision: plan.Revision, PlanDigest: plan.Digest, IssueID: start.IssueID,
		RunID: start.RunID, Attempt: start.Attempt, CompletionKey: "finish-doc", WorkNote: "Fixed edit completed.",
		WorkflowDeliveryEvidence: domain.WorkflowDeliveryEvidence{
			PatchText: patch, Summary: "Updated the fixture heading",
			Checks: []domain.WorkflowCheckResult{{Argv: check, Output: output}},
		},
	}
	first, err := worker.CompleteWorkflowExecute(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	if replay, err := worker.CompleteWorkflowExecute(ctx, request); err != nil || replay != first {
		t.Fatalf("completion replay: %+v, want %+v (%v)", replay, first, err)
	}
	d, err := owner.WorkflowDelivery(ctx, id, first.DeliveryID)
	if err != nil || d.DeliveryDigest != first.DeliveryDigest || d.PatchText != patch || !d.Current ||
		d.IssueStatus != "awaiting_accept" || d.AcceptedAt != nil {
		t.Fatalf("pending delivery: %+v (%v)", d, err)
	}
	return &muxAcceptanceFixture{f: f, repo: repo, owner: owner, plan: plan, delivery: d, db: db}
}

// runMuxAcceptancePTY runs the CLI through TestMain. Wait for the actual
// prompt before sending any input, so rejection before confirmation is visible.
func runMuxAcceptancePTY(t *testing.T, f *fixture, dir, token, input string, onPrompt func(string), args ...string) (string, error) {
	t.Helper()
	fd, err := unix.Open("/dev/ptmx", unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}
	master := os.NewFile(uintptr(fd), "accept-master")
	defer master.Close()
	if err := unix.IoctlSetPointerInt(fd, unix.TIOCSPTLCK, 0); err != nil {
		t.Fatal(err)
	}
	if err := unix.IoctlSetWinsize(fd, unix.TIOCSWINSZ, &unix.Winsize{Row: 24, Col: 80}); err != nil {
		t.Fatal(err)
	}
	peer, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), unix.TIOCGPTPEER, unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC)
	if errno != 0 {
		t.Fatal(errno)
	}
	slave := os.NewFile(peer, "accept-slave")
	defer slave.Close()
	prog, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, prog, args...)
	cmd.Dir = dir
	cmd.Env = []string{"BEAN_TEST_CLI=1", "BEAN_ADDR=" + f.addr, "BEAN_TOKEN=" + token, "PATH=" + os.Getenv("PATH"), "TMPDIR=" + t.TempDir()}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	slave.Close()
	defer func() {
		if cmd.ProcessState == nil {
			cancel()
			cmd.Wait()
		}
	}()
	var out strings.Builder
	buf := make([]byte, 4096)
	sent := false
	for {
		n, err := master.Read(buf)
		out.Write(buf[:n])
		if err != nil {
			if !errors.Is(err, unix.EIO) && !errors.Is(err, io.EOF) {
				t.Fatal(err)
			}
			break
		}
		if !sent && strings.Contains(out.String(), "Type ACCEPT") {
			if onPrompt != nil {
				onPrompt(strings.ReplaceAll(out.String(), "\r\n", "\n"))
			}
			if _, err := io.WriteString(master, input); err != nil {
				t.Fatal(err)
			}
			sent = true
		}
	}
	err = cmd.Wait()
	if ctx.Err() != nil {
		t.Fatalf("CLI timeout: %q", out.String())
	}
	return strings.ReplaceAll(out.String(), "\r\n", "\n"), err
}

func TestMuxWorkflowAcceptDevicePTY(t *testing.T) {
	t.Run("accept and replay", func(t *testing.T) { testMuxAcceptDelivery(t, false) })
	t.Run("recover local save after acceptance", func(t *testing.T) { testMuxAcceptDelivery(t, true) })
}

func testMuxAcceptDelivery(t *testing.T, conflict bool) {
	t.Helper()
	x := newMuxAcceptanceFixture(t)
	d := x.delivery
	branch := "bean/workflow/" + domain.Hash([]byte(d.ProjectID+"\x00"+d.DeliveryID+"\x00"+d.DeliveryDigest))
	git := func(args ...string) string { return runGit(t, x.repo, args...) }
	write := func(s string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(x.repo, "README.md"), []byte(s), 0644); err != nil {
			t.Fatal(err)
		}
	}
	write("user staged\n")
	git("add", "README.md")
	write("user in progress\n")

	// Even an owner with a real terminal gets a read-only view by default.
	args := x.args()
	out, err := runMuxAcceptancePTY(t, x.f, x.repo, x.f.owner, "", nil, args[:len(args)-1]...)
	if err != nil || strings.Contains(out, "Type ACCEPT") || !strings.Contains(out, d.PatchText) {
		t.Fatalf("default delivery view: %q (%v)", out, err)
	}

	var signed time.Time
	var commit string
	for round := range 2 {
		onPrompt := func(screen string) {
			preview := strings.ReplaceAll(screen, "\n| ", "\n")
			for _, want := range []string{x.plan.Digest, d.ProjectID, d.BaseCommit, d.IssueID, d.RunID, d.DeliveryID,
				d.DeliveryDigest, d.PatchSHA, d.PatchText, d.Summary, "Check [\"git\" \"diff\" \"--check\"] · exit 0", "isolated branch"} {
				if !strings.Contains(preview, want) {
					t.Fatalf("missing %q before confirmation: %q", want, screen)
				}
			}
			if round == 0 {
				current, err := x.owner.WorkflowDelivery(t.Context(), d.ProjectID, d.DeliveryID)
				if err != nil || current.AcceptedAt != nil || current.IssueStatus != "awaiting_accept" ||
					git("branch", "--format=%(refname:short)") != "main" {
					t.Fatalf("acceptance or Git changes before confirmation: %+v (%v)", current, err)
				}
				if conflict {
					// A user creates the target branch after preview. Never replace it.
					git("branch", branch, d.BaseCommit)
				}
			}
		}
		out, cmdErr := runMuxAcceptancePTY(t, x.f, x.repo, x.f.owner, "ACCEPT\n", onPrompt, args...)
		var recorded time.Time
		err := x.db.QueryRow(t.Context(), `SELECT d.accepted_at FROM bean_v2_deliveries d
			JOIN bean_v2_issues i USING (issue_id) WHERE d.delivery_id=$1 AND d.delivery_digest=$2
			AND d.run_id=$3 AND d.attempt=$4 AND i.current_delivery_id=d.delivery_id AND i.status='accepted'
			AND d.accepted_by='owner' AND (SELECT count(*) FROM bean_v2_runs)=1
			AND (SELECT count(*) FROM bean_v2_deliveries)=1 AND (SELECT count(*) FROM bean_v2_work_notes)=1`,
			d.DeliveryID, d.DeliveryDigest, d.RunID, d.Attempt).Scan(&recorded)
		if err != nil || recorded.IsZero() || (round != 0 && !signed.Equal(recorded)) {
			t.Fatalf("expected one unchanged acceptance: %v, original %v (%v), CLI %q (%v)", recorded, signed, err, out, cmdErr)
		}
		signed = recorded
		receipt := "Acceptance confirmed: " + d.DeliveryID + " · " + d.DeliveryDigest + " · owner · " + signed.UTC().Format(time.RFC3339Nano)
		if strings.Count(out, "Type ACCEPT") != 1 || strings.Count(out, receipt) != 1 {
			t.Fatalf("missing prompt or original receipt: %q (%v)", out, cmdErr)
		}
		body, err := os.ReadFile(filepath.Join(x.repo, "README.md"))
		if err != nil || string(body) != "user in progress\n" || git("show", ":README.md") != "user staged" ||
			git("branch", "--show-current") != "main" || git("rev-parse", "HEAD") != d.BaseCommit {
			t.Fatalf("working tree, index or original branch changed: %q (%v)", body, err)
		}
		if conflict && round == 0 {
			if cmdErr == nil || !strings.Contains(out, "Local save unconfirmed") || git("rev-parse", branch) != d.BaseCommit {
				t.Fatalf("expected saved acceptance and untouched conflicting branch: %q (%v)", out, cmdErr)
			}
			git("branch", "-m", branch, "user-branch")
			continue
		}
		if cmdErr != nil || !strings.Contains(out, "Git branch: "+branch) || git("branch", "--list", "--format=%(refname:short)", "bean/*") != branch {
			t.Fatalf("expected one saved branch: %q (%v)", out, cmdErr)
		}
		tip := git("rev-parse", branch)
		if (commit != "" && tip != commit) || git("rev-parse", tip+"^") != d.BaseCommit ||
			git("diff", "--binary", "--full-index", "--no-ext-diff", d.BaseCommit, tip)+"\n" != d.PatchText {
			t.Fatalf("saved commit %s does not preserve the original delivery", tip)
		}
		commit = tip
	}
}
