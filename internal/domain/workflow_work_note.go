package domain

type WorkflowWorkNote struct {
	ProjectID      string `json:"project_id"`
	DeliveryID     string `json:"delivery_id"`
	DeliveryDigest string `json:"delivery_digest"`
	NoteID         string `json:"note_id"`
	RunID          string `json:"run_id"`
	Body           string `json:"body"`
	BodySHA        string `json:"body_sha256"`
}

func (n WorkflowWorkNote) Validate(projectID, deliveryID, digest string) error {
	if !ValidProjectID(n.ProjectID) || n.ProjectID != projectID || !ValidDigest(digest) || n.DeliveryDigest != digest ||
		!ValidRequestKey(n.RunID) || n.Body == "" || len(n.Body) > MaxProjectMarkdownBytes ||
		!validEvidenceText(n.Body) || Hash([]byte(n.Body)) != n.BodySHA {
		return BadArtifact
	}
	wantDelivery, wantNote := (WorkflowExecuteCompletion{RunID: n.RunID, WorkNote: n.Body}).EvidenceIDs()
	if n.DeliveryID != deliveryID || deliveryID != wantDelivery || n.NoteID != wantNote {
		return BadArtifact
	}
	return nil
}
