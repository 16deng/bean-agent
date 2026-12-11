package domain

import "encoding/json"

type WorkflowReviewSelection struct {
	PlanDigest     string `json:"digest"`
	DeliveryID     string `json:"delivery_id"`
	DeliveryDigest string `json:"delivery_digest"`
}

func (s *WorkflowReviewSelection) UnmarshalJSON(raw []byte) error {
	var selection WorkflowReviewSelection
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
		Kind: "review", DeliveryID: r.DeliveryID, DeliveryDigest: r.DeliveryDigest,
	}
	body, _ := json.Marshal(payload)
	return Hash(body)
}

type WorkflowReviewReceipt struct {
	WorkflowRunReceipt
	TargetDeliveryID     string `json:"target_delivery_id"`
	TargetDeliveryDigest string `json:"target_delivery_sha256"`
}
