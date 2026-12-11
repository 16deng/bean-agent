package domain

import "testing"

func TestLayerKeepsOriginalLinesAfterBOM(t *testing.T) {
	for _, nl := range []string{"\n", "\r\n", "\r", "\u2028", "\u2029"} {
		title, summary := "真实标题"+nl, "实际概要"+nl
		for _, pre := range []string{"\uFEFF" + nl, "\uFEFF \t" + nl + nl} {
			text := pre + title + nl + summary + nl + "其余"
			n := KnowledgeRead{Text: text, Hash: Hash([]byte(text))}
			for level, want := range map[string]string{"title": title, "summary": summary, "full": text} {
				v, err := n.Layer(level, len(want))
				if err != nil || v.Text != want || v.Bytes != len(want) || v.LayerHash != Hash([]byte(want)) {
					t.Fatalf("%q %s: %q %v", nl, level, v.Text, err)
				}
			}
		}
		titled := "\uFEFF" + title
		v, err := (KnowledgeRead{Text: titled}).Layer("title", len(titled))
		if err != nil || v.Text != titled {
			t.Fatal("lost signature on selected source line", v, err)
		}
	}
	if v, err := (KnowledgeRead{Text: "\uFEFF\r\n"}).Layer("title", 10); err != Missing || v.Text != "" {
		t.Fatal("signature alone is not a title", v, err)
	}
}
