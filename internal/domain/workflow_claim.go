package domain

import (
	"math"
	"strings"
)

type WorkflowClaimRequest struct {
	RunID    string `json:"-"`
	Revision int    `json:"revision"`
	Digest   string `json:"digest"`
	Harness  string `json:"harness"`
}

func (r *WorkflowClaimRequest) UnmarshalJSON(raw []byte) error {
	var request WorkflowClaimRequest
	if err := decodeWorkflowFields(raw, map[string]any{
		"revision": &request.Revision, "digest": &request.Digest, "harness": &request.Harness,
	}); err != nil {
		return err
	}
	*r = request
	return nil
}

func (r WorkflowClaimRequest) Validate() error {
	if !validWorkflowClaimID(r.RunID, "run_") || r.Revision < 1 || r.Revision > math.MaxInt32 ||
		!ValidDigest(r.Digest) || !ValidRequestKey(r.Harness) {
		return Invalid
	}
	return nil
}

// WorkflowClaimScope is supplied by the control service to its admission policy.
// Device and Generation identify the authenticated worker. Role and Kind come from
// the approved issue and queued run.
type WorkflowClaimScope struct {
	ProjectID  string
	Device     string
	Generation string
	Harness    string
	Role       string
	Kind       string
}

// WorkflowClaimReceipt binds a claimed attempt to its approved inputs.
type WorkflowClaimReceipt struct {
	ProjectID          string                     `json:"project_id"`
	PlanRevision       int                        `json:"plan_revision"`
	PlanDigest         string                     `json:"plan_digest"`
	RunID              string                     `json:"run_id"`
	Attempt            int                        `json:"attempt"`
	IssueID            string                     `json:"issue_id"`
	IssueKey           string                     `json:"issue_key"`
	Kind               string                     `json:"kind"`
	Device             string                     `json:"device"`
	Generation         string                     `json:"generation"`
	Harness            string                     `json:"harness"`
	Status             string                     `json:"status"`
	BaseCommit         string                     `json:"base_commit"`
	WritePaths         []string                   `json:"write_paths"`
	UpstreamDeliveries []WorkflowUpstreamDelivery `json:"upstream_deliveries"`
}

func (r WorkflowClaimReceipt) Validate(projectID string, request WorkflowClaimRequest) error {
	if !ValidProjectID(projectID) || request.Validate() != nil ||
		r.ProjectID != projectID || r.PlanRevision != request.Revision || r.PlanDigest != request.Digest ||
		r.RunID != request.RunID || r.Harness != request.Harness || r.Attempt < 1 || r.Attempt > math.MaxInt32 ||
		r.Kind != "execute" || r.Status != "claimed" || !validWorkflowClaimID(r.IssueID, "issue_") ||
		!ValidRequestKey(r.IssueKey) || !ValidRequestKey(r.Device) || !ValidDigest(r.Generation) || r.Device == r.Generation ||
		!ValidGitCommit(r.BaseCommit) || r.WritePaths == nil || r.UpstreamDeliveries == nil {
		return Invalid
	}
	for _, scope := range r.WritePaths {
		if !validWorkflowPath(scope) {
			return Invalid
		}
	}
	issueKeys := make(map[string]bool, len(r.UpstreamDeliveries))
	deliveryIDs := make(map[string]bool, len(r.UpstreamDeliveries))
	for _, delivery := range r.UpstreamDeliveries {
		if !ValidRequestKey(delivery.IssueKey) || delivery.IssueKey == r.IssueKey || issueKeys[delivery.IssueKey] ||
			!ValidRequestKey(delivery.DeliveryID) || deliveryIDs[delivery.DeliveryID] || !ValidDigest(delivery.Digest) {
			return Invalid
		}
		issueKeys[delivery.IssueKey] = true
		deliveryIDs[delivery.DeliveryID] = true
	}
	return nil
}

func validWorkflowClaimID(id, prefix string) bool {
	digest, ok := strings.CutPrefix(id, prefix)
	return ok && ValidDigest(digest)
}
