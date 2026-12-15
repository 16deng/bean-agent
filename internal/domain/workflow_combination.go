package domain

import (
	"encoding/json"
	"math"
	"slices"
	"time"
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

func (input WorkflowCombinationInput) Source() WorkflowCombinationSource {
	return WorkflowCombinationSource{
		IssueID: input.Delivery.IssueID, DeliveryID: input.Delivery.DeliveryID,
		DeliveryDigest: input.Delivery.DeliveryDigest, ReviewRunID: input.ReviewRunID,
	}
}

func (snapshot WorkflowCombination) ChecksInOrder() WorkflowChecks {
	checks := slices.Clone(snapshot.ChecksResolved)
	for _, input := range snapshot.Inputs {
		checks = append(checks, input.ChecksResolved...)
	}
	return checks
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

type WorkflowCombinationReceipt struct {
	ProjectID           string    `json:"project_id"`
	PlanRevision        int       `json:"plan_revision"`
	PlanDigest          string    `json:"plan_digest"`
	CombinedPatchSHA256 string    `json:"combined_patch_sha256"`
	EvidenceDigest      string    `json:"evidence_digest"`
	ChecksPassed        bool      `json:"checks_passed"`
	RecordedAt          time.Time `json:"recorded_at"`
}

type WorkflowCombinationAcceptRequest struct {
	ProjectID           string `json:"project_id"`
	PlanRevision        int    `json:"plan_revision"`
	PlanDigest          string `json:"plan_digest"`
	CombinedPatchSHA256 string `json:"combined_patch_sha256"`
	EvidenceDigest      string `json:"evidence_digest"`
}

type WorkflowCombinationAcceptPayload struct {
	PlanDigest          string `json:"plan_digest"`
	CombinedPatchSHA256 string `json:"combined_patch_sha256"`
}

func (p *WorkflowCombinationAcceptPayload) UnmarshalJSON(raw []byte) error {
	var plan, patch *string
	if err := decodeWorkflowFields(raw, map[string]any{"plan_digest": &plan, "combined_patch_sha256": &patch}); err != nil || plan == nil || patch == nil {
		return Invalid
	}
	*p = WorkflowCombinationAcceptPayload{PlanDigest: *plan, CombinedPatchSHA256: *patch}
	return nil
}

func (r WorkflowCombinationAcceptRequest) Validate() error {
	if !ValidProjectID(r.ProjectID) || r.PlanRevision < 1 || r.PlanRevision > math.MaxInt32 || !ValidDigest(r.PlanDigest) ||
		!ValidDigest(r.CombinedPatchSHA256) || !ValidDigest(r.EvidenceDigest) {
		return Invalid
	}
	return nil
}

type WorkflowCombinationAcceptance struct {
	WorkflowCombinationAcceptRequest
	AcceptedBy string    `json:"accepted_by"`
	AcceptedAt time.Time `json:"accepted_at"`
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
