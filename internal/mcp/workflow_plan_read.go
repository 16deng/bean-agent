package mcp

import (
	"bytes"
	"encoding/json"
	"io"
	"math"

	"github.com/16deng/bean-agent/internal/domain"
)

var workflowPlanReadTool = tool{
	Name:        "bean_get_plan",
	Description: "Read the exact saved V2 plan revision, frozen digest and status for a project. Never falls back to the latest revision, approves, or dispatches.",
	InputSchema: objectSchema{
		Type: "object", Required: []string{"project_id", "revision"}, Properties: map[string]schema{
			"project_id": {"string", "The exact registered project ID."},
			"revision":   {"integer", "The positive revision to read, including historical revisions."},
		},
	},
}

// Reject ambiguous selectors instead of using encoding/json's last value or
// case-insensitive struct field matching. No version may be inferred.
func decodeWorkflowPlanSelection(raw json.RawMessage) (string, int, bool) {
	d := json.NewDecoder(bytes.NewReader(raw))
	if token, err := d.Token(); err != nil || token != json.Delim('{') {
		return "", 0, false
	}
	var project string
	var revision int
	seen := map[string]bool{}
	for d.More() {
		token, err := d.Token()
		key, ok := token.(string)
		if err != nil || !ok || seen[key] {
			return "", 0, false
		}
		seen[key] = true
		switch key {
		case "project_id":
			if d.Decode(&project) != nil {
				return "", 0, false
			}
		case "revision":
			if d.Decode(&revision) != nil {
				return "", 0, false
			}
		default:
			return "", 0, false
		}
	}
	if token, err := d.Token(); err != nil || token != json.Delim('}') {
		return "", 0, false
	}
	if _, err := d.Token(); err != io.EOF || !domain.ValidProjectID(project) || revision < 1 || revision > math.MaxInt32 {
		return "", 0, false
	}
	return project, revision, true
}
