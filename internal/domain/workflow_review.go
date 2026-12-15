package domain

import "encoding/json"

type WorkflowDeliverySelection struct {
	PlanDigest     string `json:"digest"`
	DeliveryID     string `json:"delivery_id"`
	DeliveryDigest string `json:"delivery_digest"`
}

func (s *WorkflowDeliverySelection) UnmarshalJSON(raw []byte) error {
	var selection WorkflowDeliverySelection
	if err := decodeWorkflowFields(raw, map[string]any{
		"digest": &selection.PlanDigest, "delivery_id": &selection.DeliveryID, "delivery_digest": &selection.DeliveryDigest,
	}); err != nil || !ValidDigest(selection.PlanDigest) || !ValidRequestKey(selection.DeliveryID) || !ValidDigest(selection.DeliveryDigest) {
		return Invalid
	}
	*s = selection
	return nil
}

type WorkflowReviewRequest struct {
	WorkflowRunRequest
	DeliveryID     string `json:"delivery_id"`
	DeliveryDigest string `json:"delivery_digest"`
}

func (r WorkflowReviewRequest) Validate() error {
	if r.WorkflowRunRequest.Validate() != nil || !ValidRequestKey(r.DeliveryID) || !ValidDigest(r.DeliveryDigest) {
		return Invalid
	}
	return nil
}

func (r WorkflowReviewRequest) PayloadDigest(projectID string) string {
	return workflowDeliveryRunDigest(projectID, r.WorkflowRunRequest, "review", r.DeliveryID, r.DeliveryDigest)
}

func workflowDeliveryRunDigest(projectID string, r WorkflowRunRequest, kind, deliveryID, deliveryDigest string) string {
	payload := struct {
		ProjectID      string `json:"project_id"`
		Revision       int    `json:"revision"`
		PlanDigest     string `json:"plan_digest"`
		IssueKey       string `json:"issue_key"`
		Kind           string `json:"kind"`
		DeliveryID     string `json:"delivery_id"`
		DeliveryDigest string `json:"delivery_digest"`
	}{
		ProjectID: projectID, Revision: r.Revision, PlanDigest: r.Digest, IssueKey: r.IssueKey,
		Kind: kind, DeliveryID: deliveryID, DeliveryDigest: deliveryDigest,
	}
	body, _ := json.Marshal(payload)
	return Hash(body)
}

type WorkflowReviewReceipt struct {
	WorkflowRunReceipt
	TargetDeliveryID     string `json:"target_delivery_id"`
	TargetDeliveryDigest string `json:"target_delivery_sha256"`
}
