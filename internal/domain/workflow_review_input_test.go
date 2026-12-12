package domain

import "testing"

func TestWorkflowReviewInputRequiresSuccessfulApprovedChecksInOrder(t *testing.T) {
	first := WorkflowCheckResult{Argv: []string{"go", "test", "./src"}}
	second := WorkflowCheckResult{Argv: []string{"git", "diff", "--check"}}
	for _, tc := range []struct {
		name   string
		checks []WorkflowCheckResult
		want   error
	}{
		{"approved", []WorkflowCheckResult{first, second}, nil},
		{"missing", []WorkflowCheckResult{first}, BadArtifact},
		{"reordered", []WorkflowCheckResult{second, first}, BadArtifact},
		{"failed", []WorkflowCheckResult{first, {Argv: second.Argv, Exit: 1}}, BadArtifact},
		{"different argument", []WorkflowCheckResult{{Argv: []string{"go", "test", "./other"}}, second}, BadArtifact},
	} {
		input := WorkflowReviewInput{
			ChecksResolved:           WorkflowChecks{first.Argv, second.Argv},
			WorkflowDeliveryEvidence: WorkflowDeliveryEvidence{PatchText: "sample", Summary: "fixture", Checks: tc.checks},
		}
		// Matching digests alone do not establish that the approved checks passed.
		var err error
		input.PatchSHA, input.TargetDeliveryDigest, err = input.WorkflowDeliveryEvidence.Digests()
		if err != nil {
			t.Fatal(err)
		}
		if err := input.ValidateEvidence(); err != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, err, tc.want)
		}
	}
}
