package domain

import "encoding/json"

// WorkflowKnowledgeReadInput is the strict JSON input to the Device read route.
type WorkflowKnowledgeReadInput WorkflowKnowledgeRequest

func (in *WorkflowKnowledgeReadInput) UnmarshalJSON(raw []byte) error {
	var request WorkflowKnowledgeRequest
	var note json.RawMessage
	if err := decodeWorkflowFields(raw, map[string]any{
		"project_id": &request.ProjectID, "plan_revision": &request.PlanRevision, "plan_digest": &request.PlanDigest,
		"issue_id": &request.IssueID, "run_id": &request.RunID, "attempt": &request.Attempt,
		"note": &note, "level": &request.Level,
	}); err != nil {
		return err
	}
	var err error
	request.Note, err = DecodeWorkflowKnowledgeNote(note)
	if err != nil || request.Validate() != nil {
		return Invalid
	}
	*in = WorkflowKnowledgeReadInput(request)
	return nil
}

// DecodeWorkflowKnowledgeNote accepts only an exact, versioned note identity.
func DecodeWorkflowKnowledgeNote(raw []byte) (ProjectMarkdownReceipt, error) {
	var note ProjectMarkdownReceipt
	if err := decodeWorkflowFields(raw, map[string]any{"alias": &note.Alias, "version": &note.Version, "sha256": &note.Digest}); err != nil || note.Validate() != nil {
		return ProjectMarkdownReceipt{}, Invalid
	}
	return note, nil
}
