package postgres

import (
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/16deng/bean-agent/internal/domain"
)

type combinationTestDelivery struct {
	domain.WorkflowCompletionReceipt
	Run         domain.WorkflowRunReceipt
	Patch       string
	ReviewRunID string
}

func completeCombinationIssue(t *testing.T, s *Store, plan domain.WorkflowPlan, issue domain.WorkflowIssueSpec, executor, reviewer domain.DeviceSession, afterExecute func()) combinationTestDelivery {
	t.Helper()
	ctx := t.Context()
	run, err := s.DelegateWorkflowRun(ctx, "owner", workflowProject, workflowRunRequest(plan, issue.IssueKey, "execute"))
	if err != nil {
		t.Fatal(err)
	}
	workflowRunExec(t, s, `UPDATE bean_v2_runs SET status='running',worker_device=$2,harness='fixture' WHERE run_id=$1`,
		run.RunID, executor.Device+":"+executor.Generation)
	workflowRunExec(t, s, `UPDATE bean_v2_issues SET status='running' WHERE issue_id=$1`, run.IssueID)
	checks := make([]domain.WorkflowCheckResult, 0, len(issue.ChecksResolved))
	for _, argv := range issue.ChecksResolved {
		checks = append(checks, domain.WorkflowCheckResult{Argv: argv, Output: "ok"})
	}
	path := issue.WritePaths[0]
	patch := "diff --git a/" + path + " b/" + path + "\n--- a/" + path + "\n+++ b/" + path + "\n@@ -1 +1 @@\n-before\n+after\n"
	delivery, err := s.CompleteWorkflowExecute(ctx, executor.Ticket, domain.WorkflowExecuteCompletion{
		ProjectID: workflowProject, PlanRevision: plan.Revision, PlanDigest: plan.Digest, IssueID: run.IssueID,
		RunID: run.RunID, Attempt: run.Attempt, CompletionKey: "done",
		WorkflowDeliveryEvidence: domain.WorkflowDeliveryEvidence{PatchText: patch, Summary: issue.Title, Checks: checks},
	}, func(string, []string, string) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	if afterExecute != nil {
		afterExecute()
	}
	review, err := s.DelegateWorkflowReview(ctx, "owner", workflowProject, domain.WorkflowReviewRequest{
		WorkflowRunRequest: workflowRunRequest(plan, issue.IssueKey, "review"),
		DeliveryID:         delivery.DeliveryID, DeliveryDigest: delivery.DeliveryDigest,
	})
	if err != nil {
		t.Fatal(err)
	}
	workflowRunExec(t, s, `UPDATE bean_v2_runs SET status='running',worker_device=$2,harness='fixture' WHERE run_id=$1`,
		review.RunID, reviewer.Device+":"+reviewer.Generation)
	_, err = s.CompleteWorkflowReview(ctx, reviewer.Ticket, domain.WorkflowReviewCompletion{
		ProjectID: workflowProject, PlanRevision: plan.Revision, PlanDigest: plan.Digest, IssueID: review.IssueID, RunID: review.RunID,
		Attempt: review.Attempt, CompletionKey: "decision", DeliveryID: delivery.DeliveryID, DeliveryDigest: delivery.DeliveryDigest,
		Verdict: "approved", Reason: "Reviewed the exact patch.",
	})
	if err != nil {
		t.Fatal(err)
	}
	return combinationTestDelivery{WorkflowCompletionReceipt: delivery, Run: run, Patch: patch, ReviewRunID: review.RunID}
}

func TestWorkflowCombinationUsesReviewedDependencyOrder(t *testing.T) {
	s := newWorkflowPlanStore(t)
	ctx := t.Context()
	spec := workflowPlanFixture()
	root, display, dependent := spec.Issues[0], spec.Issues[1], spec.Issues[2]
	root.ParentIssueKey, display.ParentIssueKey = display.IssueKey, ""
	spec.Issues = []domain.WorkflowIssueSpec{dependent, display, root}
	plan := approveWorkflowPlanFixture(t, s, draftWorkflowPlanFixture(t, s, workflowProject, spec))
	pair := func(name string) domain.DeviceSession {
		t.Helper()
		code, err := s.PairCode(ctx, "owner", name, 300)
		if err != nil {
			t.Fatal(err)
		}
		device, err := s.Redeem(ctx, code.Code)
		if err != nil {
			t.Fatal(err)
		}
		return device
	}
	executor, reviewer := pair("combination-executor"), pair("combination-reviewer")
	rejected := func(actor, project string, digest string, want error) {
		t.Helper()
		result, err := s.WorkflowCombination(ctx, actor, project, plan.Revision, digest)
		if err != want || !reflect.DeepEqual(result, domain.WorkflowCombination{}) {
			t.Fatalf("rejected combination returned %+v and %v, want %v with no inputs", result, err, want)
		}
	}
	rejected("main", workflowProject, plan.Digest, domain.Denied)
	rejected("worker", workflowProject, plan.Digest, domain.Denied)
	rejected("owner", otherWorkflowProject, plan.Digest, domain.Stale)
	rejected("owner", workflowProject, strings.Repeat("f", 64), domain.Stale)
	rejected("owner", workflowProject, plan.Digest, domain.WrongState)

	first := completeCombinationIssue(t, s, plan, root, executor, reviewer, nil)
	if _, err := s.AcceptWorkflowDelivery(ctx, "owner", workflowProject, first.DeliveryID, first.DeliveryDigest); err != nil {
		t.Fatal(err)
	}
	third := completeCombinationIssue(t, s, plan, display, executor, reviewer, nil)
	second := completeCombinationIssue(t, s, plan, dependent, executor, reviewer, func() {
		rejected("owner", workflowProject, plan.Digest, domain.WrongState)
	})
	snapshot, err := s.WorkflowCombination(ctx, "owner", workflowProject, plan.Revision, plan.Digest)
	if err != nil || snapshot.BaseCommit != spec.BaseCommit || snapshot.PlanDigest != plan.Digest ||
		!reflect.DeepEqual(snapshot.ChecksResolved, spec.ChecksResolved) || len(snapshot.Inputs) != 3 {
		t.Fatalf("combination snapshot: %+v (%v)", snapshot, err)
	}
	ordered := []domain.WorkflowIssueSpec{root, dependent, display}
	for i, want := range []combinationTestDelivery{first, second, third} {
		got := snapshot.Inputs[i]
		definition := ordered[i]
		if got.Delivery.IssueKey != want.Run.IssueKey || got.Delivery.DeliveryID != want.DeliveryID ||
			got.Delivery.DeliveryDigest != want.DeliveryDigest || got.Delivery.PatchText != want.Patch ||
			got.Delivery.PatchSHA != domain.Hash([]byte(want.Patch)) || got.ReviewRunID != want.ReviewRunID ||
			!slices.Equal(got.WritePaths, definition.WritePaths) || !slices.EqualFunc(got.ChecksResolved, definition.ChecksResolved, slices.Equal[[]string]) {
			t.Fatalf("input %d: %+v, want %+v", i, got, want)
		}
	}
	if again, err := s.WorkflowCombination(ctx, "owner", workflowProject, plan.Revision, plan.Digest); err != nil || !reflect.DeepEqual(snapshot, again) {
		t.Fatalf("unstable snapshot: %+v (%v)", again, err)
	}
	wrongPins := []domain.WorkflowUpstreamDelivery{{IssueKey: root.IssueKey, DeliveryID: first.DeliveryID, Digest: strings.Repeat("f", 64)}}
	workflowRunExec(t, s, `UPDATE bean_v2_runs SET upstream_deliveries_json=$2 WHERE run_id=$1`, second.Run.RunID, wrongPins)
	rejected("owner", workflowProject, plan.Digest, domain.BadArtifact)
	workflowRunExec(t, s, `UPDATE bean_v2_runs SET upstream_deliveries_json=$2 WHERE run_id=$1`, second.Run.RunID, second.Run.UpstreamDeliveries)
	workflowRunExec(t, s, `UPDATE bean_v2_issues SET write_paths=ARRAY['wrong.txt'] WHERE issue_id=$1`, second.Run.IssueID)
	rejected("owner", workflowProject, plan.Digest, domain.BadArtifact)
	workflowRunExec(t, s, `UPDATE bean_v2_issues SET write_paths=$2 WHERE issue_id=$1`, second.Run.IssueID, dependent.WritePaths)
	workflowRunExec(t, s, `UPDATE bean_v2_runs SET worker_device=$2 WHERE run_id=$1`, second.ReviewRunID, executor.Device+":"+executor.Generation)
	rejected("owner", workflowProject, plan.Digest, domain.ReviewRequired)
	workflowRunExec(t, s, `UPDATE bean_v2_runs SET worker_device=$2 WHERE run_id=$1`, second.ReviewRunID, reviewer.Device+":"+reviewer.Generation)

	evidence := domain.WorkflowCombinationEvidence{
		ProjectID: snapshot.ProjectID, PlanRevision: snapshot.PlanRevision, PlanDigest: snapshot.PlanDigest, BaseCommit: snapshot.BaseCommit,
		PatchText: first.Patch + second.Patch + third.Patch, Checks: []domain.WorkflowCheckResult{},
	}
	evidence.CombinedPatchSHA256 = domain.Hash([]byte(evidence.PatchText))
	for _, input := range snapshot.Inputs {
		evidence.Sources = append(evidence.Sources, input.Source())
	}
	for _, argv := range snapshot.ChecksInOrder() {
		evidence.Checks = append(evidence.Checks, domain.WorkflowCheckResult{Argv: argv, Output: "fixture output"})
	}
	denyRecord := func(actor string, input domain.WorkflowCombinationEvidence, want error) {
		t.Helper()
		refused, err := s.RecordWorkflowCombination(ctx, actor, input)
		if err != want || refused != (domain.WorkflowCombinationReceipt{}) {
			t.Fatalf("combination record returned %+v (%v), want %v", refused, err, want)
		}
	}
	denyRecord("main", evidence, domain.Denied)
	wrongSource := evidence
	wrongSource.Sources = slices.Clone(evidence.Sources)
	slices.Reverse(wrongSource.Sources)
	denyRecord("owner", wrongSource, domain.Stale)
	wrongArgv := evidence
	wrongArgv.Checks = slices.Clone(evidence.Checks)
	wrongArgv.Checks[0].Argv = []string{"different-check"}
	denyRecord("owner", wrongArgv, domain.BadArtifact)
	if got := workflowPlanCount(t, s, `SELECT count(*) FROM bean_v2_combination_evidence`); got != 0 {
		t.Fatalf("refused evidence was recorded: %d", got)
	}
	failed := evidence
	failed.Checks = slices.Clone(evidence.Checks)
	failed.Checks[0].Exit = 7
	failedReceipt, err := s.RecordWorkflowCombination(ctx, "owner", failed)
	if err != nil || failedReceipt.ChecksPassed || failedReceipt.RecordedAt.IsZero() {
		t.Fatalf("failed check evidence: %+v (%v)", failedReceipt, err)
	}
	var receipts [4]domain.WorkflowCombinationReceipt
	var failures [4]error
	var group sync.WaitGroup
	for i := range receipts {
		group.Go(func() { receipts[i], failures[i] = s.RecordWorkflowCombination(ctx, "owner", evidence) })
	}
	group.Wait()
	for i, receipt := range receipts {
		if failures[i] != nil || receipt != receipts[0] || !receipt.ChecksPassed || receipt.EvidenceDigest == failedReceipt.EvidenceDigest {
			t.Fatalf("concurrent record %d: %+v (%v)", i, receipt, failures[i])
		}
	}
	if _, err := s.DelegateWorkflowRework(ctx, "owner", workflowProject, domain.WorkflowReworkRequest{
		WorkflowRunRequest: workflowRunRequest(plan, dependent.IssueKey, "rework"),
		DeliveryID:         second.DeliveryID, DeliveryDigest: second.DeliveryDigest,
	}); err != nil {
		t.Fatal(err)
	}
	rejected("owner", workflowProject, plan.Digest, domain.WrongState)
	late := evidence
	late.Checks = slices.Clone(evidence.Checks)
	late.Checks[0].Output = "new evidence after rework"
	denyRecord("owner", late, domain.WrongState)
	spec.Reviewer = ""
	newPlan := approveWorkflowPlanFixture(t, s, draftWorkflowPlanFixture(t, s, workflowProject, spec))
	rejected("owner", workflowProject, plan.Digest, domain.Stale)
	if replay, err := s.RecordWorkflowCombination(ctx, "owner", evidence); err != nil || replay != receipts[0] {
		t.Fatalf("stored evidence changed after supersession: %+v (%v)", replay, err)
	}
	denyRecord("owner", late, domain.Stale)
	if got := workflowPlanCount(t, s, `SELECT count(*) FROM bean_v2_combination_evidence`); got != 2 {
		t.Fatalf("expected two historical evidence rows, got %d", got)
	}
	if result, err := s.WorkflowCombination(ctx, "owner", workflowProject, newPlan.Revision, newPlan.Digest); err != domain.ReviewRequired || len(result.Inputs) != 0 {
		t.Fatalf("plan without required reviews returned %+v (%v)", result, err)
	}
}
