package domain

import (
	"reflect"
	"testing"
)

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

func TestKnowledgeLayerValidKnowledgeLevelValues(t *testing.T) {
	for _, level := range []string{"title", "summary", "full"} {
		if !ValidKnowledgeLevel(level) {
			t.Fatalf("ValidKnowledgeLevel(%q) = false, want true", level)
		}
	}
	for _, level := range []string{"", "Title", "outline", "full ", " unknown"} {
		if ValidKnowledgeLevel(level) {
			t.Fatalf("ValidKnowledgeLevel(%q) = true, want false", level)
		}
	}
}

func TestKnowledgeLayerLayerRejectsInvalidArguments(t *testing.T) {
	n := KnowledgeRead{Text: "标题\n\n概要"}
	cases := []struct {
		name  string
		level string
		limit int
	}{
		{name: "invalid level", level: "outline", limit: len(n.Text)},
		{name: "empty level", level: "", limit: len(n.Text)},
		{name: "negative limit", level: "full", limit: -1},
		{name: "limit above max", level: "full", limit: MaxKnowledgeBytes + 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v, err := n.Layer(tc.level, tc.limit)
			if err != Invalid {
				t.Fatalf("Layer(%q, %d) error = %v, want %v", tc.level, tc.limit, err, Invalid)
			}
			assertKnowledgeLayerEmptyOnError(t, v)
		})
	}
}

func TestKnowledgeLayerSummaryRequiresBodyParagraph(t *testing.T) {
	for _, text := range []string{"仅有标题", "仅有标题\n\n"} {
		v, err := (KnowledgeRead{Text: text}).Layer("summary", len(text))
		if err != Missing {
			t.Fatalf("Layer(%q, summary) error = %v, want %v", text, err, Missing)
		}
		assertKnowledgeLayerEmptyOnError(t, v)
	}
}

func TestKnowledgeLayerLayerEnforcesBudget(t *testing.T) {
	const text = "标题\n\n概要正文"
	cases := []struct {
		name     string
		level    string
		selected string
	}{
		{name: "full", level: "full", selected: text},
		{name: "title", level: "title", selected: "标题\n"},
		{name: "summary", level: "summary", selected: "概要正文"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v, err := (KnowledgeRead{Text: text}).Layer(tc.level, len(tc.selected)-1)
			if err != KnowledgeBudget {
				t.Fatalf("Layer(%q, %d) error = %v, want %v", tc.level, len(tc.selected)-1, err, KnowledgeBudget)
			}
			assertKnowledgeLayerEmptyOnError(t, v)
		})
	}
}

func TestKnowledgeLayerWireSerializesAllFields(t *testing.T) {
	text := "标题\n\n概要正文"
	base := KnowledgeRead{Text: text, Hash: Hash([]byte(text))}
	layer := KnowledgeLayer{
		KnowledgeRead: base,
		Level:         "summary",
		LayerHash:     Hash([]byte("概要正文")),
		Bytes:         len("概要正文"),
	}

	baseWire := base.Wire()
	want := make(map[string]any, len(baseWire)+3)
	for key, value := range baseWire {
		want[key] = value
	}
	want["level"] = layer.Level
	want["layer_sha256"] = layer.LayerHash
	want["bytes"] = layer.Bytes

	got := layer.Wire()
	if len(got) != len(want) {
		t.Fatalf("Wire() map has %d fields, want %d: %#v", len(got), len(want), got)
	}
	for key, wantValue := range want {
		gotValue, ok := got[key]
		if !ok {
			t.Fatalf("Wire() missing field %q: %#v", key, got)
		}
		if !reflect.DeepEqual(gotValue, wantValue) {
			t.Fatalf("Wire() field %q = %#v, want %#v", key, gotValue, wantValue)
		}
	}
}

func assertKnowledgeLayerEmptyOnError(t *testing.T, v KnowledgeLayer) {
	t.Helper()
	if v.Text != "" || v.Level != "" || v.LayerHash != "" || v.Bytes != 0 {
		t.Fatalf("Layer returned partial layer with error: %#v", v)
	}
}
