package workspace

import (
	"encoding/json"
	"fmt"
	"strings"
)

type deliveryAcceptance struct {
	issue   int
	digest  string
	command string
}

func (a deliveryAcceptance) confirmationScreen(columns, height int, notice string) (string, bool) {
	width := max(1, columns-1)
	lines := detailLines(fmt.Sprintf("Accept delivery #%d?", a.issue), width)
	lines = append(lines, detailLines(a.digest, width)...)
	actions := detailLines("y Confirm  n Cancel", width)
	spare := height - len(lines) - len(actions)
	if columns < 2 || spare < 0 {
		return "Resize to confirm\nn Cancel", false
	}
	if notice != "" && spare > 0 {
		feedback := detailLines(notice, width)
		lines = append(lines, feedback[:min(spare, len(feedback))]...)
	}
	return strings.Join(append(lines, actions...), "\n"), true
}

func (s Store) openDeskDetail(item row) (string, *deliveryAcceptance) {
	if i := item.acceptDelivery; i != nil {
		detail, err := s.deliveryDetail(*i, "integration", 1, i.Final)
		if err != nil {
			return err.Error(), nil
		}
		return detail, &deliveryAcceptance{issue: i.Number, digest: i.Final}
	}
	if item.load != nil {
		return item.load(), nil
	}
	return item.detail, nil
}

func (s Store) deliveryDetail(i Issue, task string, attempt int, sha string) (string, error) {
	c, err := s.candidate(&i, task, attempt, sha)
	if err != nil {
		return "", err
	}
	reports, _ := json.MarshalIndent(c.Tests, "", "  ")
	detail := sha + "\n"
	if task == "integration" && i.Summary != "" {
		detail += "\n" + i.Summary + "\n"
	}
	return detail + "\n" + string(reports) + "\n\n" + string(c.Patch), nil
}
