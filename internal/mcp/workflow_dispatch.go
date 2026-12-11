package mcp

import (
	"bytes"
	"encoding/json"
	"io"

	"github.com/16deng/bean-agent/internal/domain"
)

var workflowIssueDispatchTool = tool{
	Name:        "bean_dispatch_issue",
	Description: "Queue the first execute run of one issue in an owner-approved V2 plan. If the reply is lost, reuse the same idempotency key and identical inputs.",
	InputSchema: objectSchema{
		Type: "object", Required: []string{"project_id", "revision", "digest", "issue_key", "idempotency_key"},
		Properties: map[string]schema{
			"project_id":      {"string", "The exact project ID."},
			"revision":        {"integer", "The owner-approved V2 plan revision."},
			"digest":          {"string", "The exact digest of that approved revision."},
			"issue_key":       {"string", "The issue key in that revision."},
			"idempotency_key": {"string", "A stable key for this one dispatch and its replays."},
		},
	},
}

// A queue operation needs each canonical selector exactly once. In particular,
// encoding/json's ordinary last-key-wins decoding must not choose the target.
func decodeWorkflowIssueDispatch(raw json.RawMessage) (string, domain.WorkflowRunRequest, bool) {
	var project string
	var request domain.WorkflowRunRequest
	fields := map[string]any{
		"project_id": &project, "revision": &request.Revision, "digest": &request.Digest,
		"issue_key": &request.IssueKey, "idempotency_key": &request.IdempotencyKey,
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	if token, err := d.Token(); err != nil || token != json.Delim('{') {
		return "", domain.WorkflowRunRequest{}, false
	}
	for d.More() {
		token, err := d.Token()
		key, valid := token.(string)
		target, expected := fields[key]
		if err != nil || !valid || !expected || d.Decode(target) != nil {
			return "", domain.WorkflowRunRequest{}, false
		}
		delete(fields, key)
	}
	if token, err := d.Token(); err != nil || token != json.Delim('}') || len(fields) != 0 {
		return "", domain.WorkflowRunRequest{}, false
	}
	if _, err := d.Token(); err != io.EOF {
		return "", domain.WorkflowRunRequest{}, false
	}
	return project, request, true
}
