package domain

import "math"

type WorkflowKnowledgeRequest struct {
	ProjectID    string                 `json:"project_id"`
	PlanRevision int                    `json:"plan_revision"`
	PlanDigest   string                 `json:"plan_digest"`
	IssueID      string                 `json:"issue_id"`
	RunID        string                 `json:"run_id"`
	Attempt      int                    `json:"attempt"`
	Note         ProjectMarkdownReceipt `json:"note"`
	Level        string                 `json:"level"`
}

func (r WorkflowKnowledgeRequest) Validate() error {
	if !ValidProjectID(r.ProjectID) || r.PlanRevision < 1 || r.PlanRevision > math.MaxInt32 || !ValidDigest(r.PlanDigest) ||
		!ValidRequestKey(r.IssueID) || !ValidRequestKey(r.RunID) || r.Attempt < 1 || r.Attempt > math.MaxInt32 ||
		r.Note.Validate() != nil || !ValidKnowledgeLevel(r.Level) {
		return Invalid
	}
	return nil
}

type WorkflowKnowledgeLayer struct {
	WorkflowKnowledgeRequest
	LayerHash string `json:"layer_sha256"`
	Bytes     int    `json:"bytes"`
	Text      string `json:"text"`
}
