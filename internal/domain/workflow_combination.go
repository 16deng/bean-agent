package domain

import (
	"encoding/json"
	"math"
)

// WorkflowCombination is an exact reviewed input snapshot for combining a plan.
type WorkflowCombination struct {
	ProjectID      string
	PlanRevision   int
	PlanDigest     string
	BaseCommit     string
	ChecksResolved WorkflowChecks
	Inputs         []WorkflowCombinationInput
}

type WorkflowCombinationInput struct {
	Delivery       WorkflowDelivery
	ReviewRunID    string
	WritePaths     []string
	ChecksResolved WorkflowChecks
}

type WorkflowCombinationSource struct {
	IssueID        string `json:"issue_id"`
	DeliveryID     string `json:"delivery_id"`
	DeliveryDigest string `json:"delivery_digest"`
	ReviewRunID    string `json:"review_run_id"`
}

// WorkflowCombinationEvidence binds the exact reviewed inputs and the actual
// checks to a patch. The input order is part of its digest.
type WorkflowCombinationEvidence struct {
	ProjectID           string                      `json:"project_id"`
	PlanRevision        int                         `json:"plan_revision"`
	PlanDigest          string                      `json:"plan_digest"`
	BaseCommit          string                      `json:"base_commit"`
	Sources             []WorkflowCombinationSource `json:"sources"`
	PatchText           string                      `json:"patch_text"`
	CombinedPatchSHA256 string                      `json:"combined_patch_sha256"`
	Checks              []WorkflowCheckResult       `json:"checks"`
}

func (e WorkflowCombinationEvidence) Digest() (string, error) {
	if !ValidProjectID(e.ProjectID) || e.PlanRevision < 1 || e.PlanRevision > math.MaxInt32 ||
		!ValidDigest(e.PlanDigest) || !ValidGitCommit(e.BaseCommit) || len(e.Sources) == 0 {
		return "", BadArtifact
	}
	seen := make(map[string]bool, len(e.Sources))
	for _, source := range e.Sources {
		if !ValidRequestKey(source.IssueID) || !ValidRequestKey(source.DeliveryID) ||
			!ValidDigest(source.DeliveryDigest) || !ValidRequestKey(source.ReviewRunID) || seen[source.IssueID] {
			return "", BadArtifact
		}
		seen[source.IssueID] = true
	}
	patch, _, err := (WorkflowDeliveryEvidence{PatchText: e.PatchText, Checks: e.Checks, Summary: "Combined workflow"}).Digests()
	if err != nil || patch != e.CombinedPatchSHA256 {
		return "", BadArtifact
	}
	encoded, err := json.Marshal(e)
	if err != nil {
		return "", err
	}
	return Hash(encoded), nil
}
