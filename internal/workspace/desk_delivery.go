package workspace

import "encoding/json"

type deliveryAcceptance struct {
	issue   int
	digest  string
	command string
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
