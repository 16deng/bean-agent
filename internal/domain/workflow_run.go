package domain

import (
	"encoding/json"
	"math"
	"time"
)

type WorkflowRunRequest struct {
	Revision       int    `json:"revision"`
	Digest         string `json:"digest"`
	IssueKey       string `json:"issue_key"`
	IdempotencyKey string `json:"idempotency_key"`
}

func (r WorkflowRunRequest) Validate() error {
	if r.Revision < 1 || r.Revision > math.MaxInt32 || !ValidDigest(r.Digest) ||
		!ValidRequestKey(r.IssueKey) || !ValidRequestKey(r.IdempotencyKey) {
		return Invalid
	}
	return nil
}

// PayloadDigest binds dispatch to a project, plan, issue, and run kind.
// The idempotency key addresses the persisted request independently.
func (r WorkflowRunRequest) PayloadDigest(projectID string) string {
	payload := struct {
		ProjectID string `json:"project_id"`
		Revision  int    `json:"revision"`
		Digest    string `json:"digest"`
		IssueKey  string `json:"issue_key"`
		Kind      string `json:"kind"`
	}{ProjectID: projectID, Revision: r.Revision, Digest: r.Digest, IssueKey: r.IssueKey, Kind: "execute"}
	encoded, _ := json.Marshal(payload)
	return Hash(encoded)
}

type WorkflowUpstreamDelivery struct {
	IssueKey   string `json:"issue_key"`
	DeliveryID string `json:"delivery_id"`
	Digest     string `json:"delivery_digest"`
}

// WorkflowRunReceipt contains the immutable facts recorded when a run is queued.
type WorkflowRunReceipt struct {
	ProjectID            string                     `json:"project_id"`
	PlanRevision         int                        `json:"plan_revision"`
	PlanDigest           string                     `json:"plan_digest"`
	IssueKey             string                     `json:"issue_key"`
	IssueID              string                     `json:"issue_id"`
	RunID                string                     `json:"run_id"`
	Attempt              int                        `json:"attempt"`
	Kind                 string                     `json:"kind"`
	IdempotencyKey       string                     `json:"idempotency_key"`
	RequestPayloadSHA256 string                     `json:"request_payload_sha256"`
	UpstreamDeliveries   []WorkflowUpstreamDelivery `json:"upstream_deliveries"`
	CreatedAt            time.Time                  `json:"created_at"`
}
