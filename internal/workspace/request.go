package workspace

import "strings"

type request struct {
	Role         string            `json:"role"`
	Instructions string            `json:"instructions"`
	Issue        int               `json:"issue,omitempty"`
	Attempt      int               `json:"attempt,omitempty"`
	Goal         string            `json:"goal,omitempty"`
	Ticket       *Ticket           `json:"ticket,omitempty"`
	Files        map[string]string `json:"files,omitempty"`
}

func structured(text string, dest any) error {
	text = strings.TrimSpace(text)
	if strings.HasPrefix(text, "```json\n") && strings.HasSuffix(text, "\n```") {
		text = strings.TrimSuffix(strings.TrimPrefix(text, "```json\n"), "\n```")
	}
	return decode([]byte(text), dest)
}
