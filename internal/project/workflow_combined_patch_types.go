package project

// WorkflowPatchInput binds exact patch bytes to one Issue's frozen write scope.
type WorkflowPatchInput struct {
	Text       string
	SHA256     string
	WritePaths []string
}

// WorkflowCombinedPatch carries the combined Git diff and SHA-256 of its bytes.
type WorkflowCombinedPatch struct {
	Text   string
	SHA256 string
}
