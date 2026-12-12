package domain

// WorkflowExecuteManifest describes the approved inputs for one running
// attempt. Knowledge content and upstream patches use scoped reads.
type WorkflowExecuteManifest struct {
	WorkflowStartReceipt
	IssueKey           string                     `json:"issue_key"`
	Title              string                     `json:"title"`
	Role               string                     `json:"role"`
	WritePaths         []string                   `json:"write_paths"`
	ChecksResolved     WorkflowChecks             `json:"checks_resolved"`
	KnowledgeManifest  *KnowledgeManifest         `json:"knowledge_manifest,omitempty"`
	UpstreamDeliveries []WorkflowUpstreamDelivery `json:"upstream_deliveries"`
}
