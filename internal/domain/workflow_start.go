package domain

import "math"

type WorkflowStartRequest struct {
	RunID      string `json:"-"`
	Attempt    int    `json:"-"`
	Revision   int    `json:"revision"`
	Digest     string `json:"digest"`
	Harness    string `json:"harness"`
	BaseCommit string `json:"base_commit"`
}

func (r *WorkflowStartRequest) UnmarshalJSON(raw []byte) error {
	var request WorkflowStartRequest
	if err := decodeWorkflowFields(raw, map[string]any{
		"revision": &request.Revision, "digest": &request.Digest, "harness": &request.Harness, "base_commit": &request.BaseCommit,
	}); err != nil {
		return err
	}
	*r = request
	return nil
}

func (r WorkflowStartRequest) Validate() error {
	claim := WorkflowClaimRequest{RunID: r.RunID, Revision: r.Revision, Digest: r.Digest, Harness: r.Harness}
	if claim.Validate() != nil || r.Attempt < 1 || r.Attempt > math.MaxInt32 || !ValidGitCommit(r.BaseCommit) {
		return Invalid
	}
	return nil
}

type WorkflowStartReceipt struct {
	ProjectID    string `json:"project_id"`
	PlanRevision int    `json:"plan_revision"`
	PlanDigest   string `json:"plan_digest"`
	IssueID      string `json:"issue_id"`
	RunID        string `json:"run_id"`
	Attempt      int    `json:"attempt"`
	Harness      string `json:"harness"`
	BaseCommit   string `json:"base_commit"`
	Status       string `json:"status"`
}
