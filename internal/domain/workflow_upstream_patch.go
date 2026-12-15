package domain

// WorkflowUpstreamPatch carries an exact signed delivery's patch and locator.
type WorkflowUpstreamPatch struct {
	WorkflowUpstreamDelivery
	PatchSHA  string `json:"patch_sha256"`
	PatchText string `json:"patch_text"`
}
