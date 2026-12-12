package postgres

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/16deng/bean-agent/internal/domain"
)

func TestWorkflowExecuteUpstreamPatchesReadSignedClosure(t *testing.T) {
	s := newWorkflowPlanStore(t)
	ctx := t.Context()
	spec := workflowPlanFixture()
	spec.Acceptor, spec.Reviewer = "main", ""
	base := domain.WorkflowIssueSpec{IssueKey: "base", Title: "Base", Role: "developer", WritePaths: []string{"base.txt"}}
	left := domain.WorkflowIssueSpec{IssueKey: "left", Title: "Left", Role: "developer", WritePaths: []string{"left.txt"}, DependsOn: []string{"base"}}
	right := domain.WorkflowIssueSpec{IssueKey: "right", Title: "Right", Role: "writer", WritePaths: []string{"right.txt"}, DependsOn: []string{"base"}}
	sibling := domain.WorkflowIssueSpec{IssueKey: "unrelated", Title: "Unrelated", Role: "writer", WritePaths: []string{"private.txt"}}
	target := domain.WorkflowIssueSpec{IssueKey: "target", Title: "Target", Role: "developer", WritePaths: []string{"target.txt"}, DependsOn: []string{"right", "left"}}
	base.ChecksResolved = domain.WorkflowChecks{{"git", "diff", "--check"}}
	// The approved order places left before right even though the target's
	// direct pins are recorded right before left.
	spec.Issues = []domain.WorkflowIssueSpec{left, sibling, target, base, right}
	plan := approveWorkflowPlanFixture(t, s, draftWorkflowPlanFixture(t, s, workflowProject, spec))
	worker := pairWorkflowClaimDevice(t, s, "patch-reader")
	other := pairWorkflowClaimDevice(t, s, "other-patch-reader")
	policy := func(role string) func(domain.WorkflowClaimScope) bool {
		want := domain.WorkflowClaimScope{ProjectID: plan.ProjectID, Device: worker.Device, Generation: worker.Generation,
			Harness: "codex", Role: role, Kind: "execute"}
		return func(actual domain.WorkflowClaimScope) bool { return actual == want }
	}
	claim := func(issue domain.WorkflowIssueSpec) (domain.WorkflowRunReceipt, domain.WorkflowStartRequest) {
		t.Helper()
		run, request := queueWorkflowClaim(t, s, plan, issue.IssueKey)
		if _, err := s.ClaimWorkflowRun(ctx, worker.Ticket, plan.ProjectID, request, policy(issue.Role)); err != nil {
			t.Fatal(err)
		}
		return run, domain.WorkflowStartRequest{
			RunID: run.RunID, Attempt: run.Attempt, Revision: plan.Revision, Digest: plan.Digest,
			Harness: request.Harness, BaseCommit: plan.Spec.BaseCommit,
		}
	}
	start := func(request domain.WorkflowStartRequest, role string) {
		t.Helper()
		if _, err := s.StartWorkflowExecute(ctx, worker.Ticket, plan.ProjectID, request, policy(role)); err != nil {
			t.Fatal(err)
		}
	}
	complete := func(issue domain.WorkflowIssueSpec, acceptor string) (domain.WorkflowRunReceipt, domain.WorkflowUpstreamPatch) {
		t.Helper()
		run, request := claim(issue)
		start(request, issue.Role)
		if len(issue.DependsOn) == 0 {
			patches, err := s.ReadWorkflowExecuteUpstreamPatches(ctx, worker.Ticket, plan.ProjectID, request, policy(issue.Role))
			if err != nil || patches == nil || len(patches) != 0 {
				t.Fatalf("root issue returned %d upstream patches (%v)", len(patches), err)
			}
		}
		checks := make([]domain.WorkflowCheckResult, 0, len(issue.ChecksResolved))
		for _, argv := range issue.ChecksResolved {
			checks = append(checks, domain.WorkflowCheckResult{Argv: argv, Output: "private check output"})
		}
		file := issue.WritePaths[0]
		patch := "diff --git a/" + file + " b/" + file + "\n--- a/" + file + "\n+++ b/" + file + "\n@@ -1 +1 @@\n-old\n+" + issue.IssueKey + " patch\n"
		delivery, err := s.CompleteWorkflowExecute(ctx, worker.Ticket, domain.WorkflowExecuteCompletion{
			ProjectID: plan.ProjectID, PlanRevision: plan.Revision, PlanDigest: plan.Digest, IssueID: run.IssueID,
			RunID: run.RunID, Attempt: run.Attempt, CompletionKey: "fixture-completion",
			WorkflowDeliveryEvidence: domain.WorkflowDeliveryEvidence{PatchText: patch, Checks: checks, Summary: "private delivery summary"},
			WorkNote:                 "private work note",
		}, func(base string, paths []string, actual string) error {
			if base != plan.Spec.BaseCommit || !slices.Equal(paths, issue.WritePaths) || actual != patch {
				return domain.BadArtifact
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.AcceptWorkflowDelivery(ctx, acceptor, plan.ProjectID, delivery.DeliveryID, delivery.DeliveryDigest); err != nil {
			t.Fatal(err)
		}
		return run, domain.WorkflowUpstreamPatch{
			WorkflowUpstreamDelivery: domain.WorkflowUpstreamDelivery{IssueKey: issue.IssueKey, DeliveryID: delivery.DeliveryID, Digest: delivery.DeliveryDigest},
			PatchSHA:                 domain.Hash([]byte(patch)), PatchText: patch,
		}
	}
	baseRun, basePatch := complete(base, "owner")
	_, leftPatch := complete(left, "main")
	rightRun, rightPatch := complete(right, "main")
	_, unrelated := complete(sibling, "owner")
	_, request := claim(target)
	reject := func(ticket, project string, req domain.WorkflowStartRequest, admit func(domain.WorkflowClaimScope) bool, want error) {
		t.Helper()
		got, err := s.ReadWorkflowExecuteUpstreamPatches(ctx, ticket, project, req, admit)
		if err != want || got != nil {
			t.Fatalf("read returned %d patches and %v, want no patches and %v", len(got), err, want)
		}
	}
	admit := policy(target.Role)
	reject(worker.Ticket, plan.ProjectID, request, admit, domain.WrongState)
	start(request, target.Role)
	reject(other.Ticket, plan.ProjectID, request, func(domain.WorkflowClaimScope) bool { return true }, domain.Denied)
	reject(worker.Ticket, plan.ProjectID, request, policy("writer"), domain.Denied)
	reject(worker.Ticket, plan.ProjectID, request, nil, domain.Denied)
	reject(worker.Ticket, otherWorkflowProject, request, admit, domain.Stale)
	wrong := request
	wrong.Harness = "different"
	reject(worker.Ticket, plan.ProjectID, wrong, admit, domain.Denied)
	wrong = request
	wrong.Attempt++
	reject(worker.Ticket, plan.ProjectID, wrong, admit, domain.Missing)
	wrong = request
	wrong.RunID = rightRun.RunID
	reject(worker.Ticket, plan.ProjectID, wrong, policy("writer"), domain.WrongState)
	wrong = request
	wrong.Digest = strings.Repeat("f", 64)
	reject(worker.Ticket, plan.ProjectID, wrong, admit, domain.Stale)

	ledger := func() string {
		t.Helper()
		var snapshot string
		err := s.Pool.QueryRow(ctx, `SELECT jsonb_build_object(
			'runs',(SELECT jsonb_agg(to_jsonb(r) ORDER BY run_id) FROM bean_v2_runs r),
			'issues',(SELECT jsonb_agg(to_jsonb(i) ORDER BY issue_id) FROM bean_v2_issues i),
			'deliveries',(SELECT jsonb_agg(to_jsonb(d) ORDER BY delivery_id) FROM bean_v2_deliveries d),
			'knowledge_reads',(SELECT count(*) FROM bean_v2_knowledge_reads))::text`).Scan(&snapshot)
		if err != nil {
			t.Fatal(err)
		}
		return snapshot
	}
	before := ledger()
	want := []domain.WorkflowUpstreamPatch{basePatch, leftPatch, rightPatch}
	read := func() {
		t.Helper()
		patches, err := s.ReadWorkflowExecuteUpstreamPatches(ctx, worker.Ticket, plan.ProjectID, request, admit)
		if err != nil || !reflect.DeepEqual(patches, want) {
			t.Fatalf("upstream read returned %d patches in the wrong scope or order (%v)", len(patches), err)
		}
		raw, err := json.Marshal(patches)
		if err != nil || strings.Contains(string(raw), "private") || strings.Contains(string(raw), unrelated.DeliveryID) ||
			strings.Contains(string(raw), worker.Ticket) {
			t.Fatal("upstream response included unrelated evidence or a credential")
		}
	}
	read()
	read()
	if after := ledger(); after != before {
		t.Fatal("upstream reads changed the workflow ledger")
	}
	workflowRunExec(t, s, `UPDATE bean_v2_deliveries SET patch_text='changed patch' WHERE delivery_id=$1`, basePatch.DeliveryID)
	reject(worker.Ticket, plan.ProjectID, request, admit, domain.BadArtifact)
	workflowRunExec(t, s, `UPDATE bean_v2_deliveries SET patch_text=$2 WHERE delivery_id=$1`, basePatch.DeliveryID, basePatch.PatchText)
	workflowRunExec(t, s, `UPDATE bean_v2_deliveries SET summary='changed summary' WHERE delivery_id=$1`, basePatch.DeliveryID)
	reject(worker.Ticket, plan.ProjectID, request, admit, domain.BadArtifact)
	workflowRunExec(t, s, `UPDATE bean_v2_deliveries SET summary='private delivery summary' WHERE delivery_id=$1`, basePatch.DeliveryID)
	setRightPins := func(pins []domain.WorkflowUpstreamDelivery) {
		t.Helper()
		workflowRunExec(t, s, `UPDATE bean_v2_runs SET upstream_deliveries_json=$2 WHERE run_id=$1`, rightRun.RunID, pins)
	}
	setRightPins([]domain.WorkflowUpstreamDelivery{unrelated.WorkflowUpstreamDelivery})
	reject(worker.Ticket, plan.ProjectID, request, admit, domain.BadArtifact)
	setRightPins(rightRun.UpstreamDeliveries)

	// A synthetic replacement leaves the original signature and every
	// downstream pin intact until the explicit corruptions below.
	replacement := seedWorkflowRunDelivery(t, s, plan, base.IssueKey, "replacement-base", baseRun.Attempt+1, true)
	replacementEvidence := domain.WorkflowDeliveryEvidence{
		PatchText: "replacement patch", Checks: []domain.WorkflowCheckResult{}, Summary: "replacement evidence",
	}
	patchSHA, digest, err := replacementEvidence.Digests()
	if err != nil {
		t.Fatal(err)
	}
	replacement.Digest = digest
	workflowRunExec(t, s, `UPDATE bean_v2_deliveries SET patch_text=$2,patch_sha256=$3,delivery_digest=$4,summary=$5 WHERE delivery_id=$1`,
		replacement.DeliveryID, replacementEvidence.PatchText, patchSHA, replacement.Digest, replacementEvidence.Summary)
	read()
	setRightPins([]domain.WorkflowUpstreamDelivery{replacement})
	reject(worker.Ticket, plan.ProjectID, request, admit, domain.BadArtifact)
	setRightPins(rightRun.UpstreamDeliveries)
	workflowRunExec(t, s, `UPDATE bean_v2_deliveries SET accepted_by=NULL,accepted_at=NULL WHERE delivery_id=$1`, basePatch.DeliveryID)
	reject(worker.Ticket, plan.ProjectID, request, admit, domain.WrongState)
	approveWorkflowPlanFixture(t, s, draftWorkflowPlanFixture(t, s, workflowProject, spec))
	reject(worker.Ticket, plan.ProjectID, request, admit, domain.Stale)
	if err := s.RevokeDevice(ctx, "owner", worker.Device, worker.Generation); err != nil {
		t.Fatal(err)
	}
	reject(worker.Ticket, plan.ProjectID, request, admit, domain.InvalidDeviceTicket)
}
