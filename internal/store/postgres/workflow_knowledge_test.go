package postgres

import (
	"strings"
	"sync"
	"testing"

	"github.com/16deng/bean-agent/internal/domain"
)

const (
	workflowKnowledgeTitle   = "# 手引き\r\n"
	workflowKnowledgeSummary = "Approved overview\r\nWith exact bytes\r\n"
	workflowKnowledgeBody    = workflowKnowledgeTitle + "\r\n" + workflowKnowledgeSummary + "\r\nFull details"
	workflowKnowledgeShort   = "猫"
)

func workflowKnowledgeManifest(t *testing.T, s *Store, budget int) *domain.KnowledgeManifest {
	t.Helper()
	note := publishWorkflowNoteFixture(t, s, workflowProject, "guide", 0, workflowKnowledgeBody)
	short := publishWorkflowNoteFixture(t, s, workflowProject, "short", 0, workflowKnowledgeShort)
	return &domain.KnowledgeManifest{BudgetBytes: budget, Entries: []domain.KnowledgeEntry{
		{
			KnowledgeChoice: domain.KnowledgeChoice{ProjectMarkdownReceipt: note, Reason: "Reference guide"},
			TitleHash:       domain.Hash([]byte(workflowKnowledgeTitle)), SummaryHash: domain.Hash([]byte(workflowKnowledgeSummary)),
		},
		{
			KnowledgeChoice: domain.KnowledgeChoice{ProjectMarkdownReceipt: short, Reason: "Reference title"},
			TitleHash:       short.Digest,
		},
	}}
}

func seedWorkflowKnowledge(t *testing.T, s *Store, spec domain.WorkflowPlanSpec) (domain.WorkflowKnowledgeRequest, domain.DeviceSession) {
	t.Helper()
	completion, worker := seedWorkflowCompletion(t, s, spec)
	return domain.WorkflowKnowledgeRequest{
		ProjectID: completion.ProjectID, PlanRevision: completion.PlanRevision, PlanDigest: completion.PlanDigest,
		IssueID: completion.IssueID, RunID: completion.RunID, Attempt: completion.Attempt,
		Note: spec.Issues[0].KnowledgeManifest.Entries[0].ProjectMarkdownReceipt, Level: "title",
	}, worker
}

func workflowKnowledgeDevice(t *testing.T, s *Store, name string) domain.DeviceSession {
	t.Helper()
	code, err := s.PairCode(t.Context(), "owner", name, 300)
	if err != nil {
		t.Fatal(err)
	}
	device, err := s.Redeem(t.Context(), code.Code)
	if err != nil {
		t.Fatal(err)
	}
	return device
}

func requireWorkflowKnowledgeFault(t *testing.T, s *Store, ticket string, request domain.WorkflowKnowledgeRequest, want domain.Fault) {
	t.Helper()
	if got, err := s.ReadWorkflowKnowledgeLayer(t.Context(), ticket, request); err != want || got != (domain.WorkflowKnowledgeLayer{}) {
		t.Fatalf("knowledge read returned %+v (%v), want empty result and %v", got, err, want)
	}
}

func requireWorkflowKnowledgeLayer(t *testing.T, s *Store, ticket string, request domain.WorkflowKnowledgeRequest, want string) {
	t.Helper()
	layer, err := s.ReadWorkflowKnowledgeLayer(t.Context(), ticket, request)
	if err != nil || layer.WorkflowKnowledgeRequest != request || layer.Text != want || layer.Bytes != len(want) || layer.LayerHash != domain.Hash([]byte(want)) {
		t.Fatalf("knowledge read returned %+v (%v), want %q with exact byte count and digest", layer, err, want)
	}
}

func TestWorkflowKnowledgeReadsExactLayers(t *testing.T) {
	s := newWorkflowPlanStore(t)
	spec := workflowPlanFixture()
	spec.Issues[0].KnowledgeManifest = workflowKnowledgeManifest(t, s, 1024)
	request, worker := seedWorkflowKnowledge(t, s, spec)
	publishWorkflowNoteFixture(t, s, workflowProject, request.Note.Alias, request.Note.Version, "Unshared new version")
	for _, tc := range []struct{ level, text string }{
		{"title", workflowKnowledgeTitle}, {"summary", workflowKnowledgeSummary}, {"full", workflowKnowledgeBody},
	} {
		request.Level = tc.level
		requireWorkflowKnowledgeLayer(t, s, worker.Ticket, request, tc.text)
		if n := workflowPlanCount(t, s, `SELECT count(*) FROM bean_v2_knowledge_reads
			WHERE run_id=$1 AND note_sha256=$2 AND level=$3 AND layer_sha256=$4 AND bytes_read=$5`,
			request.RunID, request.Note.Digest, tc.level, domain.Hash([]byte(tc.text)), len(tc.text)); n != 1 {
			t.Fatalf("%s layer wrote %d matching ledger rows", tc.level, n)
		}
	}
	request.Note = spec.Issues[0].KnowledgeManifest.Entries[1].ProjectMarkdownReceipt
	request.Level = "summary"
	requireWorkflowKnowledgeFault(t, s, worker.Ticket, request, domain.Missing)
	if n := workflowPlanCount(t, s, `SELECT count(*) FROM bean_v2_knowledge_reads`); n != 3 {
		t.Fatalf("three disclosed layers wrote %d rows", n)
	}
}

func TestWorkflowKnowledgeFencesScopeAndIntegrity(t *testing.T) {
	s := newWorkflowPlanStore(t)
	ctx := t.Context()
	spec := workflowPlanFixture()
	spec.Issues[0].KnowledgeManifest = workflowKnowledgeManifest(t, s, 1024)
	otherNote := publishWorkflowNoteFixture(t, s, workflowProject, "other-issue", 0, "Other Issue's approved note")
	spec.Issues[1].KnowledgeManifest = &domain.KnowledgeManifest{BudgetBytes: 64, Entries: []domain.KnowledgeEntry{{
		KnowledgeChoice: domain.KnowledgeChoice{ProjectMarkdownReceipt: otherNote, Reason: "Other Issue's scope"},
		TitleHash:       otherNote.Digest,
	}}}
	request, worker := seedWorkflowKnowledge(t, s, spec)
	newer := publishWorkflowNoteFixture(t, s, workflowProject, request.Note.Alias, request.Note.Version, "Unapproved version")
	for _, note := range []struct{ alias, text string }{
		{request.Note.Alias, workflowKnowledgeBody}, {"short", workflowKnowledgeShort}, {otherNote.Alias, "Other Issue's approved note"},
	} {
		publishWorkflowNoteFixture(t, s, otherWorkflowProject, note.alias, 0, note.text)
	}
	approveWorkflowPlanFixture(t, s, draftWorkflowPlanFixture(t, s, otherWorkflowProject, spec))
	other := workflowKnowledgeDevice(t, s, "other-knowledge-worker")
	for _, ticket := range []string{"", "owner", "main", strings.Repeat("e", 64)} {
		requireWorkflowKnowledgeFault(t, s, ticket, request, domain.InvalidDeviceTicket)
	}
	requireWorkflowKnowledgeFault(t, s, other.Ticket, request, domain.Denied)
	for _, tc := range []struct {
		name   string
		change func(*domain.WorkflowKnowledgeRequest)
		want   domain.Fault
	}{
		{"foreign project with the same approved plan and note", func(r *domain.WorkflowKnowledgeRequest) { r.ProjectID = otherWorkflowProject }, domain.Missing},
		{"different Issue", func(r *domain.WorkflowKnowledgeRequest) { r.IssueID = "another-issue" }, domain.Missing},
		{"different Run", func(r *domain.WorkflowKnowledgeRequest) { r.RunID = "another-run" }, domain.Missing},
		{"different attempt", func(r *domain.WorkflowKnowledgeRequest) { r.Attempt++ }, domain.Missing},
		{"different revision", func(r *domain.WorkflowKnowledgeRequest) { r.PlanRevision++ }, domain.Missing},
		{"different Plan digest", func(r *domain.WorkflowKnowledgeRequest) { r.PlanDigest = strings.Repeat("e", 64) }, domain.Stale},
		{"missing version", func(r *domain.WorkflowKnowledgeRequest) { r.Note.Version = 0 }, domain.Invalid},
		{"wildcard alias", func(r *domain.WorkflowKnowledgeRequest) { r.Note.Alias = "%" }, domain.Invalid},
		{"wildcard layer", func(r *domain.WorkflowKnowledgeRequest) { r.Level = "*" }, domain.Invalid},
		{"published but unapproved version", func(r *domain.WorkflowKnowledgeRequest) { r.Note = newer }, domain.Missing},
		{"shared but outside the Issue", func(r *domain.WorkflowKnowledgeRequest) { r.Note = otherNote }, domain.Missing},
		{"incorrect note digest", func(r *domain.WorkflowKnowledgeRequest) { r.Note.Digest = newer.Digest }, domain.Missing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changed := request
			tc.change(&changed)
			requireWorkflowKnowledgeFault(t, s, worker.Ticket, changed, tc.want)
		})
	}
	for _, status := range []string{"queued", "claimed", "completed", "failed", "needs_check"} {
		workflowRunExec(t, s, `UPDATE bean_v2_runs SET status=$2 WHERE run_id=$1`, request.RunID, status)
		requireWorkflowKnowledgeFault(t, s, worker.Ticket, request, domain.WrongState)
	}
	workflowRunExec(t, s, `UPDATE bean_v2_runs SET status='running' WHERE run_id=$1`, request.RunID)
	workflowRunExec(t, s, `UPDATE bean_v2_notes SET content=$4 WHERE project_id=$1 AND alias=$2 AND version=$3`,
		request.ProjectID, request.Note.Alias, request.Note.Version, workflowKnowledgeTitle+"\r\nTampered hidden body")
	requireWorkflowKnowledgeFault(t, s, worker.Ticket, request, domain.BadArtifact)
	workflowRunExec(t, s, `UPDATE bean_v2_notes SET content=$4 WHERE project_id=$1 AND alias=$2 AND version=$3`,
		request.ProjectID, request.Note.Alias, request.Note.Version, workflowKnowledgeBody)
	workflowRunExec(t, s, `UPDATE bean_v2_issues
		SET knowledge_manifest=jsonb_set(knowledge_manifest,'{entries,0,title_sha256}',to_jsonb($2::text)) WHERE issue_id=$1`,
		request.IssueID, newer.Digest)
	requireWorkflowKnowledgeFault(t, s, worker.Ticket, request, domain.BadArtifact)
	workflowRunExec(t, s, `UPDATE bean_v2_issues SET knowledge_manifest=$2 WHERE issue_id=$1`, request.IssueID, spec.Issues[0].KnowledgeManifest)
	workflowRunExec(t, s, `DELETE FROM bean_v2_shared_notes WHERE project_id=$1 AND alias=$2 AND version=$3 AND sha256=$4`,
		request.ProjectID, request.Note.Alias, request.Note.Version, request.Note.Digest)
	requireWorkflowKnowledgeFault(t, s, worker.Ticket, request, domain.Missing)
	workflowRunExec(t, s, `INSERT INTO bean_v2_shared_notes (project_id,alias,version,sha256) VALUES ($1,$2,$3,$4)`,
		request.ProjectID, request.Note.Alias, request.Note.Version, request.Note.Digest)
	if count := workflowPlanCount(t, s, `SELECT count(*) FROM bean_v2_knowledge_reads`); count != 0 {
		t.Fatalf("rejected reads wrote %d ledger rows", count)
	}
	requireWorkflowKnowledgeLayer(t, s, worker.Ticket, request, workflowKnowledgeTitle)
	if err := s.RevokeDevice(ctx, "owner", worker.Device, worker.Generation); err != nil {
		t.Fatal(err)
	}
	requireWorkflowKnowledgeFault(t, s, worker.Ticket, request, domain.InvalidDeviceTicket)
	replacement := workflowKnowledgeDevice(t, s, worker.Device)
	requireWorkflowKnowledgeFault(t, s, replacement.Ticket, request, domain.Denied)
	workflowRunExec(t, s, `UPDATE bean_v2_runs SET worker_device=$2 WHERE run_id=$1`, request.RunID, replacement.Device+":"+replacement.Generation)
	// Keep its Run in running state to verify that supersession alone ends read authority.
	approveWorkflowPlanFixture(t, s, draftWorkflowPlanFixture(t, s, workflowProject, spec))
	requireWorkflowKnowledgeFault(t, s, replacement.Ticket, request, domain.Stale)
	if count := workflowPlanCount(t, s, `SELECT count(*) FROM bean_v2_knowledge_reads`); count != 1 {
		t.Fatalf("only the authorized read should charge, got %d ledger rows", count)
	}
}

func TestWorkflowKnowledgeChargesConcurrentReadsPerAttempt(t *testing.T) {
	s := newWorkflowPlanStore(t)
	spec := workflowPlanFixture()
	budget := 2*len(workflowKnowledgeTitle) + len(workflowKnowledgeShort)
	spec.Issues[0].KnowledgeManifest = workflowKnowledgeManifest(t, s, budget)
	request, worker := seedWorkflowKnowledge(t, s, spec)
	oversize := request
	oversize.Level = "full"
	requireWorkflowKnowledgeFault(t, s, worker.Ticket, oversize, domain.KnowledgeBudget)
	const workers = 8
	var results [workers]domain.WorkflowKnowledgeLayer
	var failures [workers]error
	var group sync.WaitGroup
	start := make(chan struct{})
	for i := range results {
		group.Go(func() {
			<-start
			results[i], failures[i] = s.ReadWorkflowKnowledgeLayer(t.Context(), worker.Ticket, request)
		})
	}
	close(start)
	group.Wait()
	successes := 0
	for i, layer := range results {
		switch failures[i] {
		case nil:
			successes++
			if layer.WorkflowKnowledgeRequest != request || layer.Text != workflowKnowledgeTitle ||
				layer.LayerHash != domain.Hash([]byte(workflowKnowledgeTitle)) || layer.Bytes != len(workflowKnowledgeTitle) {
				t.Fatalf("concurrent read %d returned incomplete layer: %+v", i, layer)
			}
		case domain.KnowledgeBudget:
			if layer != (domain.WorkflowKnowledgeLayer{}) {
				t.Fatalf("concurrent read %d returned content with budget rejection: %+v", i, layer)
			}
		default:
			t.Fatalf("concurrent read %d returned %v", i, failures[i])
		}
	}
	if successes != 2 {
		t.Fatalf("%d reads charged against a budget covering exactly two title requests", successes)
	}
	short := request
	short.Note = spec.Issues[0].KnowledgeManifest.Entries[1].ProjectMarkdownReceipt
	requireWorkflowKnowledgeLayer(t, s, worker.Ticket, short, workflowKnowledgeShort)
	requireWorkflowKnowledgeFault(t, s, worker.Ticket, short, domain.KnowledgeBudget)
	if n := workflowPlanCount(t, s, `SELECT COALESCE(sum(bytes_read), 0) FROM bean_v2_knowledge_reads WHERE run_id=$1`, request.RunID); n != budget {
		t.Fatalf("attempt spent %d bytes, want %d", n, budget)
	}
	if n := workflowPlanCount(t, s, `SELECT count(*) FROM bean_v2_knowledge_reads WHERE run_id=$1`, request.RunID); n != 3 {
		t.Fatalf("three successful reads wrote %d rows", n)
	}
	// Simulate the next admitted attempt while the old row still claims to be running.
	next := request
	next.Attempt++
	next.RunID = "next-knowledge-run"
	workflowRunExec(t, s, `INSERT INTO bean_v2_runs
		(run_id, issue_id, attempt, kind, idempotency_key, request_payload_sha256, worker_device, harness, status)
		VALUES ($1,$2,$3,'execute','second-attempt-fixture',$4,$5,'synthetic-linux','running')`,
		next.RunID, next.IssueID, next.Attempt, next.PlanDigest, worker.Device+":"+worker.Generation)
	requireWorkflowKnowledgeFault(t, s, worker.Ticket, request, domain.WrongState)
	requireWorkflowKnowledgeLayer(t, s, worker.Ticket, next, workflowKnowledgeTitle)
	if n := workflowPlanCount(t, s, `SELECT COALESCE(sum(bytes_read), 0) FROM bean_v2_knowledge_reads WHERE run_id=$1`, next.RunID); n != len(workflowKnowledgeTitle) {
		t.Fatalf("next attempt charged %d bytes, want %d", n, len(workflowKnowledgeTitle))
	}
}

func TestWorkflowKnowledgeAllowsOnlyCurrentReviewAttempt(t *testing.T) {
	s := newWorkflowPlanStore(t)
	ctx := t.Context()
	spec := workflowPlanFixture()
	spec.Issues[0].KnowledgeManifest = workflowKnowledgeManifest(t, s, len(workflowKnowledgeTitle))
	execute, executor := seedWorkflowCompletion(t, s, spec)
	delivery, err := s.CompleteWorkflowExecute(ctx, executor.Ticket, execute, func(string, []string, string) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	review, err := s.DelegateWorkflowReview(ctx, "owner", execute.ProjectID, domain.WorkflowReviewRequest{
		WorkflowRunRequest: domain.WorkflowRunRequest{
			Revision: execute.PlanRevision, Digest: execute.PlanDigest, IssueKey: "z-root", IdempotencyKey: "knowledge-review-fixture",
		},
		DeliveryID: delivery.DeliveryID, DeliveryDigest: delivery.DeliveryDigest,
	})
	if err != nil {
		t.Fatal(err)
	}
	reviewer := workflowKnowledgeDevice(t, s, "knowledge-reviewer")
	workflowRunExec(t, s, `UPDATE bean_v2_runs SET status='running',worker_device=$2,harness='synthetic-review' WHERE run_id=$1`,
		review.RunID, reviewer.Device+":"+reviewer.Generation)
	request := domain.WorkflowKnowledgeRequest{
		ProjectID: review.ProjectID, PlanRevision: review.PlanRevision, PlanDigest: review.PlanDigest,
		IssueID: review.IssueID, RunID: review.RunID, Attempt: review.Attempt,
		Note: spec.Issues[0].KnowledgeManifest.Entries[0].ProjectMarkdownReceipt, Level: "title",
	}
	requireWorkflowKnowledgeFault(t, s, executor.Ticket, request, domain.Denied)
	workflowRunExec(t, s, `UPDATE bean_v2_issues SET current_delivery_id=NULL WHERE issue_id=$1`, review.IssueID)
	requireWorkflowKnowledgeFault(t, s, reviewer.Ticket, request, domain.WrongState)
	workflowRunExec(t, s, `UPDATE bean_v2_issues SET current_delivery_id=$2 WHERE issue_id=$1`, review.IssueID, delivery.DeliveryID)
	requireWorkflowKnowledgeLayer(t, s, reviewer.Ticket, request, workflowKnowledgeTitle)
	requireWorkflowKnowledgeFault(t, s, reviewer.Ticket, request, domain.KnowledgeBudget)
}
