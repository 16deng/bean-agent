package client

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"unicode/utf8"

	"github.com/16deng/bean-agent/internal/domain"
)

// ListWorkflowEligibleRuns reads a bounded list of selectors for the requested scope.
// The claim endpoints establish assignments and recheck the selected attempt.
func (d DeviceClient) ListWorkflowEligibleRuns(ctx context.Context, projectID string, request domain.WorkflowEligibleRunsRequest) ([]domain.WorkflowEligibleRun, error) {
	if !domain.ValidProjectID(projectID) || request.Validate() != nil {
		return nil, domain.Invalid
	}
	if d.addr == "" || !domain.ValidDigest(d.ticket) {
		return nil, domain.InvalidDeviceTicket
	}
	path := "/v2/projects/" + url.PathEscape(projectID) + "/eligible-runs"
	// Every selector fits within 1 KiB with the protocol's bounded ASCII fields.
	replyLimit := 3 + request.Limit*1024
	var status int
	raw, err := (Client{Addr: d.addr}).sendRequest(ctx, http.MethodPost, path, request, http.StatusOK, "Device "+d.ticket, true, &status, replyLimit, false)
	if err != nil {
		return nil, workflowDeviceTransitionError(status, err)
	}

	var items []json.RawMessage
	if !utf8.Valid(raw) || json.Unmarshal(raw, &items) != nil || items == nil || len(items) > request.Limit {
		return nil, invalidReply
	}
	runs := make([]domain.WorkflowEligibleRun, len(items))
	seenIssues := make(map[string]bool, len(items))
	seenRuns := make(map[string]bool, len(items))
	ticketHash := domain.Hash([]byte(d.ticket))
	for i, raw := range items {
		run := &runs[i]
		fields := map[string]any{
			"project_id": &run.ProjectID, "plan_revision": &run.PlanRevision, "plan_digest": &run.PlanDigest,
			"issue_id": &run.IssueID, "issue_key": &run.IssueKey, "run_id": &run.RunID, "attempt": &run.Attempt, "kind": &run.Kind,
		}
		if request.Kind == "review" {
			fields["target_delivery_id"] = &run.TargetDeliveryID
			fields["target_delivery_sha256"] = &run.TargetDeliveryDigest
			fields["target_run_id"] = &run.TargetRunID
			fields["target_attempt"] = &run.TargetAttempt
		}
		if !exactFields(raw, fields) || run.Validate(projectID, request) != nil || seenIssues[run.IssueID] || seenRuns[run.RunID] ||
			run.PlanRevision != runs[0].PlanRevision || run.PlanDigest != runs[0].PlanDigest {
			return nil, invalidReply
		}
		if run.Kind == "review" {
			deliveryID, _ := (domain.WorkflowExecuteCompletion{RunID: run.TargetRunID}).EvidenceIDs()
			if run.TargetDeliveryID != deliveryID {
				return nil, invalidReply
			}
		}
		metadata := []string{run.ProjectID, run.PlanDigest, run.IssueKey, run.TargetDeliveryDigest}
		if slices.Contains(metadata, d.ticket) || slices.Contains(metadata, ticketHash) {
			return nil, invalidReply
		}
		seenIssues[run.IssueID], seenRuns[run.RunID] = true, true
	}
	return runs, nil
}
