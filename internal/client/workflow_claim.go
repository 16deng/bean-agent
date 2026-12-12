package client

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"unicode/utf8"

	"github.com/16deng/bean-agent/internal/domain"
)

func (d DeviceClient) ClaimWorkflowRun(ctx context.Context, projectID string, request domain.WorkflowClaimRequest) (domain.WorkflowClaimReceipt, error) {
	if !domain.ValidProjectID(projectID) {
		return domain.WorkflowClaimReceipt{}, domain.Invalid
	}
	if err := request.Validate(); err != nil {
		return domain.WorkflowClaimReceipt{}, err
	}
	if d.addr == "" || !domain.ValidDigest(d.ticket) {
		return domain.WorkflowClaimReceipt{}, domain.InvalidDeviceTicket
	}
	path := "/v2/projects/" + url.PathEscape(projectID) + "/runs/" + url.PathEscape(request.RunID) + "/claim"
	var status int
	raw, err := (Client{Addr: d.addr}).request(ctx, http.MethodPut, path, request, http.StatusOK, "Device "+d.ticket, true, &status)
	if err != nil {
		return domain.WorkflowClaimReceipt{}, workflowDeviceTransitionError(status, err)
	}

	var receipt domain.WorkflowClaimReceipt
	var upstream []json.RawMessage
	if !utf8.Valid(raw) || !exactFields(raw, map[string]any{
		"project_id": &receipt.ProjectID, "plan_revision": &receipt.PlanRevision, "plan_digest": &receipt.PlanDigest,
		"run_id": &receipt.RunID, "attempt": &receipt.Attempt, "issue_id": &receipt.IssueID, "issue_key": &receipt.IssueKey,
		"kind": &receipt.Kind, "device": &receipt.Device, "generation": &receipt.Generation,
		"harness": &receipt.Harness, "status": &receipt.Status, "base_commit": &receipt.BaseCommit,
		"write_paths": &receipt.WritePaths, "upstream_deliveries": &upstream,
	}) || upstream == nil || receipt.Device == d.ticket || receipt.Generation == d.ticket {
		return domain.WorkflowClaimReceipt{}, invalidReply
	}
	receipt.UpstreamDeliveries, err = decodeWorkflowUpstreamDeliveries(upstream)
	if err != nil || receipt.Validate(projectID, request) != nil {
		return domain.WorkflowClaimReceipt{}, invalidReply
	}
	return receipt, nil
}

func workflowDeviceTransitionError(status int, err error) error {
	if err == ErrNoReply {
		return err
	}
	switch status {
	case http.StatusBadRequest:
		return domain.Invalid
	case http.StatusUnauthorized:
		return domain.InvalidDeviceTicket
	case http.StatusForbidden:
		return domain.Denied
	case http.StatusNotFound:
		return domain.Missing
	case http.StatusConflict:
		switch err {
		case domain.Stale, domain.WrongState, domain.BadArtifact:
			return err
		}
	case http.StatusNotImplemented:
		return domain.Unavailable
	}
	return invalidReply
}
