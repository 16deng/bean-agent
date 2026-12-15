package postgres

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/16deng/bean-agent/internal/domain"
)

func TestWorkflowReviewInputReadsOnlyApprovedEvidence(t *testing.T) {
	s := newWorkflowPlanStore(t)
	ctx := t.Context()
	spec := workflowPlanFixture()
	spec.Issues[0].KnowledgeManifest = workflowKnowledgeManifest(t, s, len(workflowKnowledgeTitle))
	issue := spec.Issues[0]
	execution, executor := seedWorkflowCompletion(t, s, spec)
	execution.Checks[0].Output = "ok\r\n测试\n"
	delivery, err := s.CompleteWorkflowExecute(ctx, executor.Ticket, execution, func(string, []string, string) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	review, err := s.DelegateWorkflowReview(ctx, "owner", workflowProject, domain.WorkflowReviewRequest{
		WorkflowRunRequest: domain.WorkflowRunRequest{
			Revision: execution.PlanRevision, Digest: execution.PlanDigest, IssueKey: issue.IssueKey, IdempotencyKey: "review-input",
		},
		DeliveryID: delivery.DeliveryID, DeliveryDigest: delivery.DeliveryDigest,
	})
	if err != nil {
		t.Fatal(err)
	}
	reviewer := pairWorkflowClaimDevice(t, s, "input-reviewer")
	request := domain.WorkflowReviewStartRequest{
		Claim: domain.WorkflowReviewClaimRequest{
			RunID: review.RunID, Attempt: review.Attempt, Revision: review.PlanRevision, Digest: review.PlanDigest,
			Harness: "review-fixture", DeliveryID: delivery.DeliveryID, DeliveryDigest: delivery.DeliveryDigest,
		},
		BaseCommit: spec.BaseCommit,
	}
	scope := domain.WorkflowClaimScope{ProjectID: workflowProject, Device: reviewer.Device, Generation: reviewer.Generation,
		Harness: request.Claim.Harness, Role: spec.Reviewer, Kind: "review"}
	admit := func(actual domain.WorkflowClaimScope) bool { return actual == scope }
	if _, err := s.ClaimWorkflowReview(ctx, reviewer.Ticket, workflowProject, request.Claim, admit); err != nil {
		t.Fatal(err)
	}
	started, err := s.StartWorkflowReview(ctx, reviewer.Ticket, workflowProject, request, admit)
	if err != nil {
		t.Fatal(err)
	}
	state := func() string {
		t.Helper()
		var snapshot string
		if err := s.Pool.QueryRow(ctx, `SELECT jsonb_build_object(
			'run',to_jsonb(r),'issue',to_jsonb(i),'delivery',to_jsonb(d),
			'reads',(SELECT count(*) FROM bean_v2_knowledge_reads),
			'receipts',(SELECT count(*) FROM bean_v2_review_receipts))::text
			FROM bean_v2_runs r JOIN bean_v2_issues i USING (issue_id)
			JOIN bean_v2_deliveries d ON d.delivery_id=r.target_delivery_id WHERE r.run_id=$1`, review.RunID).Scan(&snapshot); err != nil {
			t.Fatal(err)
		}
		return snapshot
	}
	before := state()
	want := domain.WorkflowReviewInput{
		WorkflowReviewStartReceipt: started,
		IssueKey:                   issue.IssueKey,
		Title:                      issue.Title,
		Role:                       spec.Reviewer,
		ChecksResolved:             issue.ChecksResolved,
		KnowledgeManifest:          issue.KnowledgeManifest,
		PatchSHA:                   domain.Hash([]byte(execution.PatchText)),
		WorkflowDeliveryEvidence:   execution.WorkflowDeliveryEvidence,
	}
	for range 2 {
		got, err := s.ReadWorkflowReviewInput(ctx, reviewer.Ticket, workflowProject, request, admit)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("reviewer did not receive the exact frozen inputs and evidence (%v)", err)
		}
		raw, err := json.Marshal(got)
		if err != nil || !strings.Contains(string(raw), `"write_paths":[]`) {
			t.Fatal("review input must explicitly grant no writes")
		}
		for _, private := range []string{executor.Ticket, executor.Device, reviewer.Ticket, reviewer.Generation, spec.Goal,
			spec.Issues[1].Title, "With exact bytes", "Synthetic work note", execution.CompletionKey, delivery.PayloadSHA} {
			if strings.Contains(string(raw), private) {
				t.Fatal("review input disclosed private data outside the review scope")
			}
		}
	}
	if state() != before {
		t.Fatal("input reads changed the review, heartbeat, delivery, or knowledge budget")
	}
	note := domain.WorkflowKnowledgeRequest{
		ProjectID: review.ProjectID, PlanRevision: review.PlanRevision, PlanDigest: review.PlanDigest,
		IssueID: review.IssueID, RunID: review.RunID, Attempt: review.Attempt,
		Note: issue.KnowledgeManifest.Entries[0].ProjectMarkdownReceipt, Level: "title",
	}
	requireWorkflowKnowledgeLayer(t, s, reviewer.Ticket, note, workflowKnowledgeTitle)
	requireWorkflowKnowledgeFault(t, s, reviewer.Ticket, note, domain.KnowledgeBudget)
	refuse := func() {
		t.Helper()
		before := state()
		got, err := s.ReadWorkflowReviewInput(ctx, reviewer.Ticket, workflowProject, request, admit)
		if err != domain.BadArtifact || !reflect.DeepEqual(got, domain.WorkflowReviewInput{}) || state() != before {
			t.Fatalf("inconsistent data escaped or changed the ledger (%v)", err)
		}
	}
	workflowRunExec(t, s, `UPDATE bean_v2_deliveries SET patch_text='altered' WHERE delivery_id=$1`, delivery.DeliveryID)
	refuse()
	workflowRunExec(t, s, `UPDATE bean_v2_deliveries SET patch_text=$2,patch_sha256=repeat('a',64) WHERE delivery_id=$1`, delivery.DeliveryID, execution.PatchText)
	refuse()
	workflowRunExec(t, s, `UPDATE bean_v2_deliveries SET patch_sha256=$2,checks_json='[{}]' WHERE delivery_id=$1`, delivery.DeliveryID, want.PatchSHA)
	refuse()
	workflowRunExec(t, s, `UPDATE bean_v2_deliveries SET checks_json=$2,summary='changed' WHERE delivery_id=$1`, delivery.DeliveryID, execution.Checks)
	refuse()
	workflowRunExec(t, s, `UPDATE bean_v2_deliveries SET summary=$2 WHERE delivery_id=$1`, delivery.DeliveryID, execution.Summary)
	workflowRunExec(t, s, `UPDATE bean_v2_issues SET checks_json='[]' WHERE issue_id=$1`, review.IssueID)
	refuse()
	workflowRunExec(t, s, `UPDATE bean_v2_issues SET checks_json=$2,knowledge_manifest=NULL WHERE issue_id=$1`, review.IssueID, issue.ChecksResolved)
	refuse()
	workflowRunExec(t, s, `UPDATE bean_v2_issues SET knowledge_manifest=$2,title='changed' WHERE issue_id=$1`, review.IssueID, issue.KnowledgeManifest)
	refuse()
	workflowRunExec(t, s, `UPDATE bean_v2_issues SET title=$2 WHERE issue_id=$1`, review.IssueID, issue.Title)
	if _, err := s.CompleteWorkflowReview(ctx, reviewer.Ticket, domain.WorkflowReviewCompletion{
		ProjectID: workflowProject, PlanRevision: review.PlanRevision, PlanDigest: review.PlanDigest,
		IssueID: review.IssueID, RunID: review.RunID, Attempt: review.Attempt, CompletionKey: "input-decision",
		DeliveryID: delivery.DeliveryID, DeliveryDigest: delivery.DeliveryDigest, Verdict: "approved", Reason: "Checked the evidence.",
	}); err != nil {
		t.Fatal(err)
	}
	if got, err := s.ReadWorkflowReviewInput(ctx, reviewer.Ticket, workflowProject, request, admit); err != domain.WrongState ||
		!reflect.DeepEqual(got, domain.WorkflowReviewInput{}) {
		t.Fatalf("completed review disclosed evidence or returned wrong fault (%v)", err)
	}
}

func TestWorkflowReviewInputRequiresCurrentIndependentAssignment(t *testing.T) {
	s := newWorkflowPlanStore(t)
	ctx := t.Context()
	fixture := seedWorkflowReviewClaim(t, s)
	request := domain.WorkflowReviewStartRequest{Claim: fixture.request, BaseCommit: fixture.plan.Spec.BaseCommit}
	reviewer := pairWorkflowClaimDevice(t, s, "input-reviewer")
	other := pairWorkflowClaimDevice(t, s, "unassigned-reviewer")
	allow := func(domain.WorkflowClaimScope) bool { return true }
	refuse := func(ticket string, req domain.WorkflowReviewStartRequest, policy func(domain.WorkflowClaimScope) bool, want error) {
		t.Helper()
		got, err := s.ReadWorkflowReviewInput(ctx, ticket, workflowProject, req, policy)
		if err != want || !reflect.DeepEqual(got, domain.WorkflowReviewInput{}) {
			t.Fatalf("review input disclosed data or returned wrong fault, got %v, want %v", err, want)
		}
	}
	refuse(reviewer.Ticket, request, allow, domain.Denied)
	if _, err := s.ClaimWorkflowReview(ctx, reviewer.Ticket, workflowProject, request.Claim, allow); err != nil {
		t.Fatal(err)
	}
	refuse(reviewer.Ticket, request, allow, domain.WrongState)
	started, err := s.StartWorkflowReview(ctx, reviewer.Ticket, workflowProject, request, allow)
	if err != nil {
		t.Fatal(err)
	}
	refuse(reviewer.Ticket, request, nil, domain.Denied)
	refuse(reviewer.Ticket, request, func(domain.WorkflowClaimScope) bool { return false }, domain.Denied)
	refuse("owner", request, allow, domain.InvalidDeviceTicket)
	refuse(other.Ticket, request, allow, domain.Denied)
	refuse(fixture.executor.Ticket, request, allow, domain.Denied)
	approveWorkflowPlanFixture(t, s, draftWorkflowPlanFixture(t, s, otherWorkflowProject, fixture.plan.Spec))
	if got, err := s.ReadWorkflowReviewInput(ctx, reviewer.Ticket, otherWorkflowProject, request, allow); err != domain.Missing ||
		!reflect.DeepEqual(got, domain.WorkflowReviewInput{}) {
		t.Fatalf("cross-project review disclosed evidence or returned wrong fault (%v)", err)
	}
	for _, tc := range []struct {
		change func(*domain.WorkflowReviewStartRequest)
		want   error
	}{
		{func(r *domain.WorkflowReviewStartRequest) { r.BaseCommit = "HEAD" }, domain.Invalid},
		{func(r *domain.WorkflowReviewStartRequest) { r.BaseCommit = strings.Repeat("b", 40) }, domain.Stale},
		{func(r *domain.WorkflowReviewStartRequest) { r.Claim.Digest = strings.Repeat("b", 64) }, domain.Stale},
		{func(r *domain.WorkflowReviewStartRequest) { r.Claim.DeliveryDigest = strings.Repeat("c", 64) }, domain.Stale},
		{func(r *domain.WorkflowReviewStartRequest) { r.Claim.DeliveryID = "old-delivery" }, domain.Stale},
		{func(r *domain.WorkflowReviewStartRequest) { r.Claim.Attempt++ }, domain.Missing},
		{func(r *domain.WorkflowReviewStartRequest) { r.Claim.RunID = fixture.execution.RunID }, domain.Missing},
		{func(r *domain.WorkflowReviewStartRequest) { r.Claim.Harness = "other-harness" }, domain.Denied},
	} {
		changed := request
		tc.change(&changed)
		refuse(reviewer.Ticket, changed, allow, tc.want)
	}
	// A later signed upstream delivery cannot replace the execution's pin.
	later := seedWorkflowRunDelivery(t, s, fixture.plan, "z-root", "later-signed", 2, true)
	got, err := s.ReadWorkflowReviewInput(ctx, reviewer.Ticket, workflowProject, request, allow)
	if err != nil || !reflect.DeepEqual(got.WorkflowReviewStartReceipt, started) ||
		!reflect.DeepEqual(got.UpstreamDeliveries, fixture.execution.UpstreamDeliveries) || got.KnowledgeManifest != nil ||
		got.ChecksResolved == nil || len(got.ChecksResolved) != 0 || got.Checks == nil || len(got.Checks) != 0 {
		t.Fatalf("review lost its original pins or empty checks (%v)", err)
	}
	workflowRunExec(t, s, `UPDATE bean_v2_runs SET upstream_deliveries_json=$2 WHERE run_id=$1`, started.RunID, []domain.WorkflowUpstreamDelivery{later})
	refuse(reviewer.Ticket, request, allow, domain.BadArtifact)
	workflowRunExec(t, s, `UPDATE bean_v2_runs SET upstream_deliveries_json=$2 WHERE run_id=$1`, started.RunID, started.UpstreamDeliveries)
	workflowRunExec(t, s, `UPDATE bean_v2_issues SET current_delivery_id=NULL WHERE issue_id=$1`, started.IssueID)
	refuse(reviewer.Ticket, request, allow, domain.Stale)
	workflowRunExec(t, s, `UPDATE bean_v2_issues SET current_delivery_id=$2 WHERE issue_id=$1`, started.IssueID, started.TargetDeliveryID)
	workflowRunExec(t, s, `UPDATE bean_v2_runs SET last_heartbeat_at=NULL WHERE run_id=$1`, started.RunID)
	refuse(reviewer.Ticket, request, allow, domain.WrongState)
	workflowRunExec(t, s, `UPDATE bean_v2_runs SET status='needs_check',last_heartbeat_at=statement_timestamp() WHERE run_id=$1`, started.RunID)
	refuse(reviewer.Ticket, request, allow, domain.WrongState)
	approveWorkflowPlanFixture(t, s, draftWorkflowPlanFixture(t, s, workflowProject, workflowPlanFixture()))
	refuse(reviewer.Ticket, request, allow, domain.Stale)
	if err := s.RevokeDevice(ctx, "owner", reviewer.Device, reviewer.Generation); err != nil {
		t.Fatal(err)
	}
	refuse(reviewer.Ticket, request, allow, domain.InvalidDeviceTicket)
}
