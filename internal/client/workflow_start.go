package client

import (
	"context"
	"fmt"
	"net/http"
	"net/url"

	"github.com/16deng/bean-agent/internal/domain"
)

func (d DeviceClient) StartWorkflowExecute(ctx context.Context, projectID string, request domain.WorkflowStartRequest) (domain.WorkflowStartReceipt, error) {
	if !domain.ValidProjectID(projectID) || request.Validate() != nil {
		return domain.WorkflowStartReceipt{}, domain.Invalid
	}
	if d.addr == "" || !domain.ValidDigest(d.ticket) {
		return domain.WorkflowStartReceipt{}, domain.InvalidDeviceTicket
	}
	path := fmt.Sprintf("/v2/projects/%s/runs/%s/attempts/%d/start", url.PathEscape(projectID), url.PathEscape(request.RunID), request.Attempt)
	var status int
	raw, err := (Client{Addr: d.addr}).request(ctx, http.MethodPut, path, request, http.StatusOK, "Device "+d.ticket, true, &status)
	if err != nil {
		return domain.WorkflowStartReceipt{}, workflowDeviceTransitionError(status, err)
	}
	var receipt domain.WorkflowStartReceipt
	if !exactFields(raw, map[string]any{
		"project_id": &receipt.ProjectID, "plan_revision": &receipt.PlanRevision, "plan_digest": &receipt.PlanDigest,
		"issue_id": &receipt.IssueID, "run_id": &receipt.RunID, "attempt": &receipt.Attempt, "harness": &receipt.Harness,
		"base_commit": &receipt.BaseCommit, "status": &receipt.Status,
	}) || receipt.ProjectID != projectID || receipt.PlanRevision != request.Revision || receipt.PlanDigest != request.Digest ||
		receipt.RunID != request.RunID || receipt.Attempt != request.Attempt || receipt.Harness != request.Harness ||
		receipt.BaseCommit != request.BaseCommit || !validWorkflowID(receipt.IssueID, "issue_") || receipt.Status != "running" {
		return domain.WorkflowStartReceipt{}, invalidReply
	}
	return receipt, nil
}
