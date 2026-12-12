package domain

type WorkflowReworkRequest struct {
	WorkflowRunRequest
	DeliveryID     string `json:"delivery_id"`
	DeliveryDigest string `json:"delivery_digest"`
}

func (r WorkflowReworkRequest) Validate() error {
	if r.WorkflowRunRequest.Validate() != nil || !ValidRequestKey(r.DeliveryID) || !ValidDigest(r.DeliveryDigest) {
		return Invalid
	}
	return nil
}

func (r WorkflowReworkRequest) PayloadDigest(projectID string) string {
	return workflowDeliveryRunDigest(projectID, r.WorkflowRunRequest, "rework", r.DeliveryID, r.DeliveryDigest)
}

type WorkflowReworkReceipt struct {
	WorkflowRunReceipt
	PreviousDeliveryID     string `json:"previous_delivery_id"`
	PreviousDeliveryDigest string `json:"previous_delivery_sha256"`
}
