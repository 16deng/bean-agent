package domain

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// WorkflowExecuteManifest describes the approved inputs for one running
// attempt. Knowledge content and upstream patches use scoped reads.
type WorkflowExecuteManifest struct {
	WorkflowStartReceipt
	IssueKey           string                     `json:"issue_key"`
	ParentIssueKey     string                     `json:"parent_issue_key,omitempty"`
	ParentTitle        string                     `json:"parent_title,omitempty"`
	Title              string                     `json:"title"`
	Role               string                     `json:"role"`
	WritePaths         []string                   `json:"write_paths"`
	ChecksResolved     WorkflowChecks             `json:"checks_resolved"`
	KnowledgeManifest  *KnowledgeManifest         `json:"knowledge_manifest,omitempty"`
	UpstreamDeliveries []WorkflowUpstreamDelivery `json:"upstream_deliveries"`
}

// ValidateScope checks the shape of the frozen issue selection.
func (m WorkflowExecuteManifest) ValidateScope() error {
	if !ValidRequestKey(m.IssueKey) || !ValidRequestKey(m.Role) || !utf8.ValidString(m.Title) || strings.TrimSpace(m.Title) == "" ||
		strings.ContainsFunc(m.Title, unicode.IsControl) || m.WritePaths == nil ||
		m.ChecksResolved == nil || m.ChecksResolved.Validate() != nil || !validWorkflowManifest(m.KnowledgeManifest) {
		return Invalid
	}
	if m.ParentIssueKey != "" || m.ParentTitle != "" {
		if !ValidRequestKey(m.ParentIssueKey) || m.ParentIssueKey == m.IssueKey || !utf8.ValidString(m.ParentTitle) ||
			strings.TrimSpace(m.ParentTitle) == "" || strings.ContainsFunc(m.ParentTitle, unicode.IsControl) {
			return Invalid
		}
	}
	for _, path := range m.WritePaths {
		if !validWorkflowPath(path) {
			return Invalid
		}
	}
	return nil
}
