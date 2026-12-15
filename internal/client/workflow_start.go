package client

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"

	"github.com/16deng/bean-agent/internal/domain"
)

func (d DeviceClient) StartWorkflowExecute(ctx context.Context, projectID string, request domain.WorkflowStartRequest) (domain.WorkflowStartReceipt, error) {
	raw, err := d.requestWorkflowExecution(ctx, http.MethodPut, projectID, request, "start")
	if err != nil {
		return domain.WorkflowStartReceipt{}, err
	}
	var receipt domain.WorkflowStartReceipt
	if !exactFields(raw, workflowExecutionReceiptFields(&receipt)) || !validWorkflowExecutionReceipt(receipt, projectID, request) {
		return domain.WorkflowStartReceipt{}, invalidReply
	}
	return receipt, nil
}

func (d DeviceClient) HeartbeatWorkflowExecute(ctx context.Context, projectID string, request domain.WorkflowStartRequest) (domain.WorkflowHeartbeatReceipt, error) {
	raw, err := d.requestWorkflowExecution(ctx, http.MethodPut, projectID, request, "heartbeat")
	if err != nil {
		return domain.WorkflowHeartbeatReceipt{}, err
	}
	var receipt domain.WorkflowHeartbeatReceipt
	fields := workflowExecutionReceiptFields(&receipt.WorkflowStartReceipt)
	fields["last_heartbeat_at"] = &receipt.LastHeartbeatAt
	if !exactFields(raw, fields) || !validWorkflowExecutionReceipt(receipt.WorkflowStartReceipt, projectID, request) || receipt.LastHeartbeatAt.IsZero() {
		return domain.WorkflowHeartbeatReceipt{}, invalidReply
	}
	return receipt, nil
}

func (d DeviceClient) requestWorkflowExecution(ctx context.Context, method, projectID string, request domain.WorkflowStartRequest, action string) (json.RawMessage, error) {
	if !domain.ValidProjectID(projectID) || request.Validate() != nil {
		return nil, domain.Invalid
	}
	if d.addr == "" || !domain.ValidDigest(d.ticket) {
		return nil, domain.InvalidDeviceTicket
	}
	path := fmt.Sprintf("/v2/projects/%s/runs/%s/attempts/%d/%s", url.PathEscape(projectID), url.PathEscape(request.RunID), request.Attempt, action)
	var status int
	raw, err := (Client{Addr: d.addr}).request(ctx, method, path, request, http.StatusOK, "Device "+d.ticket, true, &status)
	if err != nil {
		return nil, workflowDeviceTransitionError(status, err)
	}
	return raw, nil
}

func workflowExecutionReceiptFields(receipt *domain.WorkflowStartReceipt) map[string]any {
	return map[string]any{
		"project_id": &receipt.ProjectID, "plan_revision": &receipt.PlanRevision, "plan_digest": &receipt.PlanDigest,
		"issue_id": &receipt.IssueID, "run_id": &receipt.RunID, "attempt": &receipt.Attempt, "harness": &receipt.Harness,
		"base_commit": &receipt.BaseCommit, "status": &receipt.Status,
	}
}

func validWorkflowExecutionReceipt(receipt domain.WorkflowStartReceipt, projectID string, request domain.WorkflowStartRequest) bool {
	return receipt.ProjectID == projectID && receipt.PlanRevision == request.Revision && receipt.PlanDigest == request.Digest &&
		receipt.RunID == request.RunID && receipt.Attempt == request.Attempt && receipt.Harness == request.Harness &&
		receipt.BaseCommit == request.BaseCommit && validWorkflowID(receipt.IssueID, "issue_") && receipt.Status == "running"
}
