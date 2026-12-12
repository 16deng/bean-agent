package workspace

import (
	"context"
	"math"
	"slices"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/project"
)

// VerifyWorkflowCombination combines a reviewed Store snapshot locally and
// checks the resulting files. Failed commands are returned as check evidence.
func VerifyWorkflowCombination(ctx context.Context, c Config, root string, snapshot domain.WorkflowCombination) (domain.WorkflowCombinationEvidence, error) {
	if !domain.ValidProjectID(snapshot.ProjectID) || snapshot.PlanRevision < 1 || snapshot.PlanRevision > math.MaxInt32 ||
		!domain.ValidDigest(snapshot.PlanDigest) || !domain.ValidGitCommit(snapshot.BaseCommit) || len(snapshot.Inputs) == 0 {
		return domain.WorkflowCombinationEvidence{}, domain.BadArtifact
	}
	evidence := domain.WorkflowCombinationEvidence{
		ProjectID: snapshot.ProjectID, PlanRevision: snapshot.PlanRevision, PlanDigest: snapshot.PlanDigest,
		BaseCommit: snapshot.BaseCommit, Sources: make([]domain.WorkflowCombinationSource, 0, len(snapshot.Inputs)),
	}
	patches := make([]project.WorkflowPatchInput, 0, len(snapshot.Inputs))
	checks := slices.Clone(snapshot.ChecksResolved)
	seen := make(map[string]bool, len(snapshot.Inputs))
	for _, input := range snapshot.Inputs {
		delivery := input.Delivery
		if delivery.PlanRevision != snapshot.PlanRevision || delivery.PlanDigest != snapshot.PlanDigest || delivery.BaseCommit != snapshot.BaseCommit ||
			!delivery.Current || delivery.ReviewVerdict == nil || *delivery.ReviewVerdict != "approved" ||
			!domain.ValidRequestKey(input.ReviewRunID) || seen[delivery.IssueID] || delivery.Validate(snapshot.ProjectID, delivery.DeliveryID) != nil {
			return domain.WorkflowCombinationEvidence{}, domain.BadArtifact
		}
		seen[delivery.IssueID] = true
		evidence.Sources = append(evidence.Sources, domain.WorkflowCombinationSource{
			IssueID: delivery.IssueID, DeliveryID: delivery.DeliveryID, DeliveryDigest: delivery.DeliveryDigest, ReviewRunID: input.ReviewRunID,
		})
		patches = append(patches, project.WorkflowPatchInput{Text: delivery.PatchText, SHA256: delivery.PatchSHA, WritePaths: input.WritePaths})
		checks = append(checks, input.ChecksResolved...)
	}
	if checks.Validate() != nil {
		return domain.WorkflowCombinationEvidence{}, domain.BadArtifact
	}
	combined, err := project.WithWorkflowCombinedCheckout(ctx, root, snapshot.BaseCommit, patches, func(checkout string) error {
		var err error
		evidence.Checks, err = RunWorkflowChecks(ctx, c, checkout, checks)
		return err
	})
	if err != nil {
		return domain.WorkflowCombinationEvidence{}, err
	}
	evidence.PatchText, evidence.CombinedPatchSHA256 = combined.Text, combined.SHA256
	if _, err := evidence.Digest(); err != nil {
		return domain.WorkflowCombinationEvidence{}, err
	}
	return evidence, nil
}
