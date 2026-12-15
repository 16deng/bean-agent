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

// A queue operation needs an unambiguous frame as well as exact selectors.
// Check the original bytes before a last-key-wins decode can choose the target.
// The MCP param metadata member is optional and is not part of the dispatch.
func exactWorkflowDispatchEnvelope(raw []byte) bool {
	frame, ok := uniqueWorkflowJSONObject(raw)
	if !ok || len(frame) != 4 || frame["jsonrpc"] == nil || frame["id"] == nil || frame["method"] == nil {
		return false
	}
	params, ok := uniqueWorkflowJSONObject(frame["params"])
	return ok && params["name"] != nil && params["arguments"] != nil &&
		(len(params) == 2 || (len(params) == 3 && params["_meta"] != nil))
}

func decodeWorkflowIssueDispatch(raw json.RawMessage) (string, domain.WorkflowRunRequest, bool) {
	var project string
	var request domain.WorkflowRunRequest
	fields := map[string]any{
		"project_id": &project, "revision": &request.Revision, "digest": &request.Digest,
		"issue_key": &request.IssueKey, "idempotency_key": &request.IdempotencyKey,
	}
	args, ok := uniqueWorkflowJSONObject(raw)
	if !ok || len(args) != len(fields) {
		return "", domain.WorkflowRunRequest{}, false
	}
	for key, target := range fields {
		if json.Unmarshal(args[key], target) != nil {
			return "", domain.WorkflowRunRequest{}, false
		}
	}
	return project, request, true
}

func uniqueWorkflowJSONObject(raw []byte) (map[string]json.RawMessage, bool) {
	fields := make(map[string]json.RawMessage)
	d := json.NewDecoder(bytes.NewReader(raw))
	if token, err := d.Token(); err != nil || token != json.Delim('{') {
		return nil, false
	}
	for d.More() {
		token, err := d.Token()
		key, valid := token.(string)
		var value json.RawMessage
		if err != nil || !valid || fields[key] != nil || d.Decode(&value) != nil {
			return nil, false
		}
		fields[key] = value
	}
	if token, err := d.Token(); err != nil || token != json.Delim('}') {
		return nil, false
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, false
	}
	return fields, true
}
