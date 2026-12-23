package postgres

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/16deng/bean-agent/internal/domain"
)

func TestWorkflowExecuteManifestPinsApprovedInputs(t *testing.T) {
	s := newWorkflowPlanStore(t)
	ctx := t.Context()
	spec := workflowPlanFixture()
	spec.Issues[2].ChecksResolved = domain.WorkflowChecks{{"go", "test", "./src"}, {"git", "diff", "--check"}}
	spec.Issues[2].KnowledgeManifest = workflowKnowledgeManifest(t, s, 128)
	plan := approveWorkflowPlanFixture(t, s, draftWorkflowPlanFixture(t, s, workflowProject, spec))
	executor := pairWorkflowClaimDevice(t, s, "manifest-executor")
	other := pairWorkflowClaimDevice(t, s, "manifest-other")
	upstream := completeCombinationIssue(t, s, plan, spec.Issues[0], executor, other, nil)
	if _, err := s.AcceptWorkflowDelivery(ctx, "owner", plan.ProjectID, upstream.DeliveryID, upstream.DeliveryDigest); err != nil {
		t.Fatal(err)
	}
	pin := domain.WorkflowUpstreamDelivery{IssueKey: spec.Issues[0].IssueKey, DeliveryID: upstream.DeliveryID, Digest: upstream.DeliveryDigest}
	queued, claim := queueWorkflowClaim(t, s, plan, "b-dependent")
	request := domain.WorkflowStartRequest{
		RunID: queued.RunID, Attempt: queued.Attempt, Revision: plan.Revision, Digest: plan.Digest,
		Harness: claim.Harness, BaseCommit: plan.Spec.BaseCommit,
	}
	scope := domain.WorkflowClaimScope{ProjectID: plan.ProjectID, Device: executor.Device,
		Generation: executor.Generation, Harness: claim.Harness, Role: "developer", Kind: "execute"}
	admit := func(actual domain.WorkflowClaimScope) bool { return actual == scope }
	refuse := func(ticket string, req domain.WorkflowStartRequest, policy func(domain.WorkflowClaimScope) bool, want error) {
		t.Helper()
		if got, err := s.ReadWorkflowExecuteManifest(ctx, ticket, plan.ProjectID, req, policy); err != want || !reflect.DeepEqual(got, domain.WorkflowExecuteManifest{}) {
			t.Fatalf("manifest exposed data or returned wrong fault, got %v, want %v", err, want)
		}
	}
	refuse(executor.Ticket, request, nil, domain.Denied)
	refuse("owner", request, admit, domain.InvalidDeviceTicket)
	refuse(executor.Ticket, request, admit, domain.Denied)
	if _, err := s.ClaimWorkflowRun(ctx, executor.Ticket, plan.ProjectID, claim, admit); err != nil {
		t.Fatal(err)
	}
	refuse(executor.Ticket, request, admit, domain.WrongState)
	started, err := s.StartWorkflowExecute(ctx, executor.Ticket, plan.ProjectID, request, admit)
	if err != nil {
		t.Fatal(err)
	}
	refuse(other.Ticket, request, func(domain.WorkflowClaimScope) bool { return true }, domain.Denied)
	refuse(executor.Ticket, request, func(domain.WorkflowClaimScope) bool { return false }, domain.Denied)
	bad := request
	bad.BaseCommit = strings.Repeat("e", 40)
	refuse(executor.Ticket, bad, admit, domain.Stale)
	bad = request
	bad.Harness = "different"
	refuse(executor.Ticket, bad, admit, domain.Denied)
	bad = request
	bad.Attempt++
	refuse(executor.Ticket, bad, admit, domain.Missing)
	heartbeat := func() time.Time {
		t.Helper()
		var got time.Time
		if err := s.Pool.QueryRow(ctx, `SELECT last_heartbeat_at FROM bean_v2_runs WHERE run_id=$1`, request.RunID).Scan(&got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	before := heartbeat()
	want := domain.WorkflowExecuteManifest{
		WorkflowStartReceipt: started,
		IssueKey:             spec.Issues[2].IssueKey,
		ParentIssueKey:       spec.Issues[2].ParentIssueKey,
		ParentTitle:          spec.Issues[0].Title,
		Title:                spec.Issues[2].Title,
		Role:                 spec.Issues[2].Role,
		WritePaths:           spec.Issues[2].WritePaths,
		ChecksResolved:       spec.Issues[2].ChecksResolved,
		KnowledgeManifest:    spec.Issues[2].KnowledgeManifest,
		UpstreamDeliveries:   []domain.WorkflowUpstreamDelivery{pin},
	}
	for range 2 {
		got, err := s.ReadWorkflowExecuteManifest(ctx, executor.Ticket, plan.ProjectID, request, admit)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("did not read the selected frozen issue and inputs (%v)", err)
		}
		raw, err := json.Marshal(got)
		if err != nil || strings.Contains(string(raw), spec.Issues[1].Title) ||
			strings.Contains(string(raw), "With exact bytes") || strings.Contains(string(raw), executor.Ticket) {
			t.Fatal("manifest carried another issue, knowledge text, or a credential")
		}
	}
	if !heartbeat().Equal(before) || workflowPlanCount(t, s, `SELECT count(*) FROM bean_v2_knowledge_reads`) != 0 {
		t.Fatal("manifest reading refreshed heartbeat or consumed knowledge budget")
	}
	approveWorkflowPlanFixture(t, s, draftWorkflowPlanFixture(t, s, workflowProject, spec))
	refuse(executor.Ticket, request, admit, domain.Stale)
	if err := s.RevokeDevice(ctx, "owner", executor.Device, executor.Generation); err != nil {
		t.Fatal(err)
	}
	refuse(executor.Ticket, request, admit, domain.InvalidDeviceTicket)
}
