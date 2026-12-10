package codex

func Function(name, description string, fields map[string]string) Tool {
	p := map[string]any{}
	req := []string{}
	for k, v := range fields {
		p[k] = map[string]string{"type": "string", "description": v}
		req = append(req, k)
	}
	return Tool{Type: "function", Name: name, Description: description, Schema: map[string]any{"type": "object", "properties": p, "required": req, "additionalProperties": false}}
}
