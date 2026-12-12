package mcp

import (
	"bytes"
	"encoding/json"
	"io"
	"unicode/utf8"

	"github.com/16deng/bean-agent/internal/domain"
)

var workflowNoteSearchTool = tool{
	Name:        "bean_search_workflow_notes",
	Description: "Find V2 note version selectors in one explicit project using the control credential. With main, only owner-approved shared versions are searchable. No note text, publication, or import.",
	InputSchema: objectSchema{
		Type: "object", Required: []string{"project_id"}, Properties: map[string]schema{
			"project_id": {"string", "The exact registered project ID."},
			"query":      {"string", "Literal case-sensitive search term. Omit to list."},
			"after":      {"string", "Exclusive alias cursor from the previous page for this project and query."},
		},
	},
}

func decodeWorkflowNoteSearch(raw json.RawMessage) (string, domain.ProjectMarkdownSearch, bool) {
	var project string
	var query domain.ProjectMarkdownSearch
	if !utf8.Valid(raw) {
		return "", query, false
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	if token, err := d.Token(); err != nil || token != json.Delim('{') {
		return "", query, false
	}
	seen := map[string]bool{}
	for d.More() {
		token, err := d.Token()
		key, ok := token.(string)
		if err != nil || !ok || seen[key] {
			return "", query, false
		}
		seen[key] = true
		value, err := d.Token()
		field, ok := value.(string)
		if err != nil || !ok {
			return "", query, false
		}
		switch key {
		case "project_id":
			project = field
		case "query":
			query.Query = field
		case "after":
			query.After = field
		default:
			return "", query, false
		}
	}
	if token, err := d.Token(); err != nil || token != json.Delim('}') {
		return "", query, false
	}
	if _, err := d.Token(); err != io.EOF || !domain.ValidProjectID(project) || query.Validate() != nil {
		return "", query, false
	}
	return project, query, true
}
