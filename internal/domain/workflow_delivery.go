package domain

import (
	"bytes"
	"encoding/json"
	"io"
	"math"
	"strings"
	"time"
	"unicode/utf8"
)

type WorkflowCheckResult struct {
	Argv   []string `json:"argv"`
	Exit   int      `json:"exit"`
	Output string   `json:"output"`
}

func (c *WorkflowCheckResult) UnmarshalJSON(raw []byte) error {
	var argv []*string
	var exit *int
	var output *string
	fields := map[string]any{"argv": &argv, "exit": &exit, "output": &output}
	if err := decodeWorkflowFields(raw, fields); err != nil || argv == nil || exit == nil || output == nil {
		return Invalid
	}
	result := WorkflowCheckResult{Argv: make([]string, len(argv)), Exit: *exit, Output: *output}
	for i, arg := range argv {
		if arg == nil {
			return Invalid
		}
		result.Argv[i] = *arg
	}
	*c = result
	return nil
}

func decodeWorkflowFields(raw []byte, fields map[string]any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	token, err := dec.Token()
	if err != nil || token != json.Delim('{') {
		return Invalid
	}
	for dec.More() {
		token, err := dec.Token()
		name, ok := token.(string)
		field, expected := fields[name]
		if err != nil || !ok || !expected || dec.Decode(field) != nil {
			return Invalid
		}
		delete(fields, name)
	}
	token, err = dec.Token()
	if err != nil || token != json.Delim('}') || len(fields) != 0 {
		return Invalid
	}
	if _, err := dec.Token(); err != io.EOF {
		return Invalid
	}
	return nil
}

// decodeWorkflowFieldsWithOptional requires all required keys and permits only
// the named optional keys (each at most once).
func decodeWorkflowFieldsWithOptional(raw []byte, required, optional map[string]any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	token, err := dec.Token()
	if err != nil || token != json.Delim('{') {
		return Invalid
	}
	seenOptional := make(map[string]bool, len(optional))
	for dec.More() {
		token, err := dec.Token()
		name, ok := token.(string)
		if err != nil || !ok {
			return Invalid
		}
		if field, exists := required[name]; exists {
			if dec.Decode(field) != nil {
				return Invalid
			}
			delete(required, name)
			continue
		}
		if field, exists := optional[name]; exists {
			if seenOptional[name] || dec.Decode(field) != nil {
				return Invalid
			}
			seenOptional[name] = true
			continue
		}
		return Invalid
	}
	token, err = dec.Token()
	if err != nil || token != json.Delim('}') || len(required) != 0 {
		return Invalid
	}
	if _, err := dec.Token(); err != io.EOF {
		return Invalid
	}
	return nil
}

type WorkflowDeliveryEvidence struct {
	PatchText string                `json:"patch_text"`
	Checks    []WorkflowCheckResult `json:"checks"`
	Summary   string                `json:"summary"`
}

// Digests binds the exact patch bytes and ordered check evidence to the summary.
// Review decisions and acceptance state can change without changing this digest.
func (e WorkflowDeliveryEvidence) Digests() (patchSHA, deliveryDigest string, err error) {
	if !validEvidenceText(e.PatchText) || !validEvidenceText(e.Summary) ||
		strings.TrimSpace(e.Summary) == "" || e.Checks == nil {
		return "", "", Invalid
	}
	for _, check := range e.Checks {
		if !validWorkflowChecks(WorkflowChecks{check.Argv}) || !validEvidenceText(check.Output) {
			return "", "", Invalid
		}
	}
	patchSHA = Hash([]byte(e.PatchText))
	payload, err := json.Marshal(struct {
		PatchSHA string                `json:"patch_sha256"`
		Checks   []WorkflowCheckResult `json:"checks"`
		Summary  string                `json:"summary"`
	}{patchSHA, e.Checks, e.Summary})
	if err != nil {
		return "", "", err
	}
	return patchSHA, Hash(payload), nil
}

func validEvidenceText(s string) bool {
	return utf8.ValidString(s) && !strings.ContainsRune(s, 0)
}

type WorkflowDelivery struct {
	ProjectID      string `json:"project_id"`
	PlanRevision   int    `json:"plan_revision"`
	PlanDigest     string `json:"plan_digest"`
	BaseCommit     string `json:"base_commit"`
	IssueID        string `json:"issue_id"`
	IssueKey       string `json:"issue_key"`
	RunID          string `json:"run_id"`
	Attempt        int    `json:"attempt"`
	DeliveryID     string `json:"delivery_id"`
	PatchSHA       string `json:"patch_sha256"`
	DeliveryDigest string `json:"delivery_digest"`
	WorkflowDeliveryEvidence
	Current       bool       `json:"current"`
	IssueStatus   string     `json:"issue_status"`
	ReviewVerdict *string    `json:"review_verdict"`
	AcceptedAt    *time.Time `json:"accepted_at"`
}

func (d WorkflowDelivery) Validate(projectID, deliveryID string) error {
	if !ValidProjectID(d.ProjectID) || d.ProjectID != projectID ||
		!ValidRequestKey(d.DeliveryID) || d.DeliveryID != deliveryID ||
		!ValidRequestKey(d.IssueID) || !ValidRequestKey(d.IssueKey) || !ValidRequestKey(d.RunID) ||
		d.PlanRevision < 1 || d.PlanRevision > math.MaxInt32 || d.Attempt < 1 || d.Attempt > math.MaxInt32 ||
		!ValidDigest(d.PlanDigest) || !ValidGitCommit(d.BaseCommit) ||
		(d.ReviewVerdict != nil && *d.ReviewVerdict != "approved" && *d.ReviewVerdict != "rejected") ||
		(d.AcceptedAt != nil && d.AcceptedAt.IsZero()) {
		return BadArtifact
	}
	switch d.IssueStatus {
	case "pending", "ready", "running", "in_review", "rework", "awaiting_accept", "accepted", "needs_check":
	default:
		return BadArtifact
	}
	patchSHA, digest, err := d.WorkflowDeliveryEvidence.Digests()
	if err != nil || patchSHA != d.PatchSHA || digest != d.DeliveryDigest {
		return BadArtifact
	}
	return nil
}
