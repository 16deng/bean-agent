package domain

import "slices"

// WorkflowReviewInput contains the assigned reviewer's read-only scope and
// the exact execution evidence. Knowledge text requires a separate charged read.
type WorkflowReviewInput struct {
	WorkflowReviewStartReceipt
	IssueKey          string             `json:"issue_key"`
	Title             string             `json:"title"`
	Role              string             `json:"role"`
	ChecksResolved    WorkflowChecks     `json:"checks_resolved"`
	KnowledgeManifest *KnowledgeManifest `json:"knowledge_manifest,omitempty"`
	PatchSHA          string             `json:"patch_sha256"`
	WorkflowDeliveryEvidence
}

// ValidateEvidence checks the target digest and each approved check in order.
func (r WorkflowReviewInput) ValidateEvidence() error {
	patch, digest, err := r.WorkflowDeliveryEvidence.Digests()
	if err != nil || patch != r.PatchSHA || digest != r.TargetDeliveryDigest ||
		r.ChecksResolved == nil || len(r.Checks) != len(r.ChecksResolved) {
		return BadArtifact
	}
	for i, check := range r.Checks {
		if check.Exit != 0 || !slices.Equal(check.Argv, r.ChecksResolved[i]) {
			return BadArtifact
		}
	}
	return nil
}
