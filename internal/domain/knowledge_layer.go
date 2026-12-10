package domain

import "strings"

const KnowledgeBudget Fault = "knowledge_budget_exceeded"

type KnowledgeLayer struct {
	KnowledgeRead
	Level     string `json:"level"`
	LayerHash string `json:"layer_sha256"`
	Bytes     int    `json:"bytes"`
}

func (v KnowledgeLayer) Wire() map[string]any {
	r := v.KnowledgeRead.Wire()
	r["level"], r["layer_sha256"], r["bytes"] = v.Level, v.LayerHash, v.Bytes
	return r
}

func ValidKnowledgeLevel(level string) bool {
	return level == "title" || level == "summary" || level == "full"
}

// Title is the first nonblank line, summary the following nonblank paragraph.
// Keep original line endings and never substitute a longer layer for a missing one.
func (n KnowledgeRead) Layer(level string, limit int) (KnowledgeLayer, error) {
	if !ValidKnowledgeLevel(level) || limit < 0 || limit > MaxKnowledgeBytes {
		return KnowledgeLayer{}, Invalid
	}
	if level != "full" {
		lines := strings.SplitAfter(n.Text, "\n")
		next := func(i int) int {
			for i < len(lines) && strings.TrimSpace(lines[i]) == "" {
				i++
			}
			return i
		}
		i := next(0)
		if i == len(lines) {
			return KnowledgeLayer{}, Missing
		}
		if level == "title" {
			n.Text = lines[i]
		} else {
			i = next(i + 1)
			if i == len(lines) {
				return KnowledgeLayer{}, Missing
			}
			j := i + 1
			for j < len(lines) && strings.TrimSpace(lines[j]) != "" {
				j++
			}
			n.Text = strings.Join(lines[i:j], "")
		}
	}
	if len(n.Text) > limit {
		return KnowledgeLayer{}, KnowledgeBudget
	}
	return KnowledgeLayer{KnowledgeRead: n, Level: level, LayerHash: Hash([]byte(n.Text)), Bytes: len(n.Text)}, nil
}
