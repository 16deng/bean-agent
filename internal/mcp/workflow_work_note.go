package mcp

import (
	"encoding/json"

	"github.com/16deng/bean-agent/internal/domain"
)

var workflowWorkNoteTool = tool{
	Name:        "bean_get_accepted_work_note",
	Description: "Read the exact owner-accepted V2 work note for one project and delivery using its delivery digest. Owner or current main only. Pure read: no acceptance, publication, import, or fallback to another delivery.",
	InputSchema: objectSchema{
		Type: "object", Required: []string{"project_id", "delivery_id", "delivery_digest"}, Properties: map[string]schema{
			"project_id":      {"string", "The exact registered project ID."},
			"delivery_id":     {"string", "The exact delivery ID from the completion receipt; no latest-delivery fallback."},
			"delivery_digest": {"string", "The exact SHA-256 delivery digest from the same receipt."},
		},
	},
}

// Check the exact selector object before any request is sent. Reject unknown
// or duplicate fields and never infer a digest or fall back to a newer delivery.
func decodeAcceptedWorkNoteSelection(raw json.RawMessage) (string, string, string, bool) {
	fields, ok := uniqueWorkflowJSONObject(raw)
	if !ok || len(fields) != 3 {
		return "", "", "", false
	}
	var project, delivery, digest string
	for _, field := range []struct {
		key    string
		target *string
	}{
		{"project_id", &project}, {"delivery_id", &delivery}, {"delivery_digest", &digest},
	} {
		value, exists := fields[field.key]
		if !exists || json.Unmarshal(value, field.target) != nil {
			return "", "", "", false
		}
	}
	if !domain.ValidProjectID(project) || !domain.ValidRequestKey(delivery) || !domain.ValidDigest(digest) {
		return "", "", "", false
	}
	return project, delivery, digest, true
}
