package domain

import (
	"encoding/json"
	"math"
	"strings"
)

// The canonical request includes the trailing newline from json.Encoder.
const MaxWorkflowCompletionJSON = 1 << 20

// A Delivery reuses the evidence and adds only bounded identifiers, digests,
// states, and a timestamp. Reserve space for this metadata on readback.
const MaxWorkflowDeliveryJSON = MaxWorkflowCompletionJSON + 1024

type WorkflowExecuteCompletion struct {
	ProjectID     string `json:"project_id"`
	PlanRevision  int    `json:"plan_revision"`
	PlanDigest    string `json:"plan_digest"`
	IssueID       string `json:"issue_id"`
	RunID         string `json:"run_id"`
	Attempt       int    `json:"attempt"`
	CompletionKey string `json:"completion_key"`
	WorkflowDeliveryEvidence
	WorkNote string `json:"work_note"`
}

func (c *WorkflowExecuteCompletion) UnmarshalJSON(raw []byte) error {
	var completion WorkflowExecuteCompletion
	var patch, note *string
	if err := decodeWorkflowFields(raw, map[string]any{
		"project_id": &completion.ProjectID, "plan_revision": &completion.PlanRevision,
		"plan_digest": &completion.PlanDigest, "issue_id": &completion.IssueID,
		"run_id": &completion.RunID, "attempt": &completion.Attempt, "completion_key": &completion.CompletionKey,
		"patch_text": &patch, "checks": &completion.Checks, "summary": &completion.Summary, "work_note": &note,
	}); err != nil || patch == nil || note == nil {
		return Invalid
	}
	completion.PatchText, completion.WorkNote = *patch, *note
	*c = completion
	return nil
}

// CheckWorkflowWritePaths applies the same component boundaries used for plan
// validation. An approved directory authorizes its descendants.
func CheckWorkflowWritePaths(scope, paths []string) error {
	type directory struct {
		children map[string]*directory
		allowed  bool
	}
	root := &directory{}
	for _, entry := range scope {
		if !validWorkflowPath(entry) {
			return BadArtifact
		}
		node := root
		for component := range strings.SplitSeq(entry, "/") {
			if node.children == nil {
				node.children = make(map[string]*directory)
			}
			child := node.children[component]
			if child == nil {
				child = &directory{}
				node.children[component] = child
			}
			node = child
		}
		node.allowed = true
	}
	for _, file := range paths {
		if !validWorkflowPath(file) {
			return BadArtifact
		}
		node := root
		for component := range strings.SplitSeq(file, "/") {
			node = node.children[component]
			if node == nil {
				return Denied
			}
			if node.allowed {
				break
			}
		}
		if !node.allowed {
			return Denied
		}
	}
	return nil
}

// Digests binds a completion key to its exact attempt, evidence, and work note.
func (c WorkflowExecuteCompletion) Digests() (patchSHA, deliveryDigest, payloadSHA string, err error) {
	if !ValidProjectID(c.ProjectID) || !ValidDigest(c.PlanDigest) ||
		!ValidRequestKey(c.IssueID) || !ValidRequestKey(c.RunID) || !ValidRequestKey(c.CompletionKey) ||
		c.PlanRevision < 1 || c.PlanRevision > math.MaxInt32 || c.Attempt < 1 || c.Attempt > math.MaxInt32 ||
		len(c.WorkNote) > MaxProjectMarkdownBytes || !validEvidenceText(c.WorkNote) {
		return "", "", "", Invalid
	}
	patch, delivery, err := c.WorkflowDeliveryEvidence.Digests()
	if err != nil {
		return "", "", "", err
	}
	serialized, err := json.Marshal(c)
	if err != nil {
		return "", "", "", err
	}
	if len(serialized)+1 > MaxWorkflowCompletionJSON {
		return "", "", "", Invalid
	}
	return patch, delivery, Hash(serialized), nil
}

type WorkflowCompletionReceipt struct {
	ProjectID      string `json:"project_id"`
	PlanRevision   int    `json:"plan_revision"`
	PlanDigest     string `json:"plan_digest"`
	IssueID        string `json:"issue_id"`
	RunID          string `json:"run_id"`
	Attempt        int    `json:"attempt"`
	CompletionKey  string `json:"completion_key"`
	PayloadSHA     string `json:"payload_sha256"`
	DeliveryID     string `json:"delivery_id"`
	DeliveryDigest string `json:"delivery_digest"`
	WorkNoteID     string `json:"work_note_id,omitempty"`
}

func (c WorkflowExecuteCompletion) EvidenceIDs() (deliveryID, workNoteID string) {
	runDigest := Hash([]byte(c.RunID))
	if c.WorkNote != "" {
		workNoteID = "work_note_" + runDigest
	}
	return "delivery_" + runDigest, workNoteID
}
