package postgres

import (
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/16deng/bean-agent/internal/domain"
)

func TestWorkflowCombinationOwnerAcceptsOneSuccessfulCurrentResult(t *testing.T) {
	s := newWorkflowPlanStore(t)
	ctx := t.Context()
	spec := workflowPlanFixture()
	spec.Issues = spec.Issues[:1]
	plan := approveWorkflowPlanFixture(t, s, draftWorkflowPlanFixture(t, s, workflowProject, spec))
	executor := pairWorkflowClaimDevice(t, s, "combined-signoff-executor")
	reviewer := pairWorkflowClaimDevice(t, s, "combined-signoff-reviewer")
	delivery := completeCombinationIssue(t, s, plan, plan.Spec.Issues[0], executor, reviewer, nil)
	snapshot, err := s.WorkflowCombination(ctx, "owner", workflowProject, plan.Revision, plan.Digest)
	if err != nil || len(snapshot.Inputs) != 1 {
		t.Fatalf("reviewed inputs: %+v (%v)", snapshot, err)
	}
	evidence := domain.WorkflowCombinationEvidence{
		ProjectID: workflowProject, PlanRevision: plan.Revision, PlanDigest: plan.Digest, BaseCommit: plan.Spec.BaseCommit,
		Sources: []domain.WorkflowCombinationSource{snapshot.Inputs[0].Source()}, PatchText: delivery.Patch,
		CombinedPatchSHA256: domain.Hash([]byte(delivery.Patch)), Checks: []domain.WorkflowCheckResult{},
	}
	for _, argv := range snapshot.ChecksInOrder() {
		evidence.Checks = append(evidence.Checks, domain.WorkflowCheckResult{Argv: argv, Output: "fixture report"})
	}
	record := func(input domain.WorkflowCombinationEvidence) domain.WorkflowCombinationAcceptRequest {
		t.Helper()
		receipt, err := s.RecordWorkflowCombination(ctx, "owner", input)
		if err != nil {
			t.Fatal(err)
		}
		return domain.WorkflowCombinationAcceptRequest{
			ProjectID: workflowProject, PlanRevision: plan.Revision, PlanDigest: plan.Digest,
			CombinedPatchSHA256: receipt.CombinedPatchSHA256, EvidenceDigest: receipt.EvidenceDigest,
		}
	}
	rejected := func(actor string, request domain.WorkflowCombinationAcceptRequest, want error) {
		t.Helper()
		if acceptance, err := s.AcceptWorkflowCombination(ctx, actor, request); err != want || acceptance != (domain.WorkflowCombinationAcceptance{}) {
			t.Fatalf("refused acceptance: %+v (%v), want %v", acceptance, err, want)
		}
	}
	failed := evidence
	failed.Checks = slices.Clone(evidence.Checks)
	failed.Checks[0].Exit = 1
	rejected("owner", record(failed), domain.WrongState)
	request := record(evidence)
	rejected("main", request, domain.Denied)
	wrongPatch := request
	wrongPatch.CombinedPatchSHA256 = strings.Repeat("f", 64)
	rejected("owner", wrongPatch, domain.Stale)
	wrongEvidence := request
	wrongEvidence.EvidenceDigest = strings.Repeat("b", 64)
	rejected("owner", wrongEvidence, domain.Missing)
	workflowRunExec(t, s, `UPDATE bean_v2_runs SET worker_device=$2 WHERE run_id=$1`, delivery.ReviewRunID, executor.Device+":"+executor.Generation)
	rejected("owner", request, domain.ReviewRequired)
	workflowRunExec(t, s, `UPDATE bean_v2_runs SET worker_device=$2 WHERE run_id=$1`, delivery.ReviewRunID, reviewer.Device+":"+reviewer.Generation)

	var acceptances [4]domain.WorkflowCombinationAcceptance
	var failures [4]error
	var group sync.WaitGroup
	for i := range acceptances {
		group.Go(func() { acceptances[i], failures[i] = s.AcceptWorkflowCombination(ctx, "owner", request) })
	}
	group.Wait()
	for i, got := range acceptances {
		if failures[i] != nil || got != acceptances[0] || got.AcceptedBy != "owner" || got.AcceptedAt.IsZero() ||
			got.WorkflowCombinationAcceptRequest != request {
			t.Fatalf("concurrent acceptance %d: %+v (%v)", i, got, failures[i])
		}
	}
	other := evidence
	other.Checks = slices.Clone(evidence.Checks)
	other.Checks[0].Output = "fresh successful evidence"
	rejected("owner", record(other), domain.WrongState)
	if count := workflowPlanCount(t, s, `SELECT count(*) FROM bean_v2_combination_evidence WHERE accepted_at IS NOT NULL`); count != 1 {
		t.Fatalf("expected one signed evidence row, got %d", count)
	}
	if _, err := s.DelegateWorkflowRework(ctx, "owner", workflowProject, domain.WorkflowReworkRequest{
		WorkflowRunRequest: workflowRunRequest(plan, spec.Issues[0].IssueKey, "post-signoff-rework"),
		DeliveryID:         delivery.DeliveryID, DeliveryDigest: delivery.DeliveryDigest,
	}); err != domain.WrongState {
		t.Fatalf("signed combination permitted rework: %v", err)
	}
	approveWorkflowPlanFixture(t, s, draftWorkflowPlanFixture(t, s, workflowProject, spec))
	rejected("owner", request, domain.Stale)
	if count := workflowPlanCount(t, s, `SELECT count(*) FROM bean_v2_combination_evidence WHERE accepted_at IS NOT NULL`); count != 1 {
		t.Fatalf("old signature was lost after new plan approval: %d", count)
	}
}
