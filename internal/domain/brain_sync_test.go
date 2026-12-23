package domain

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func brainCardFixture(id, body string) BrainCard {
	return BrainCard{
		ID: id, Title: "Card " + id, Kind: "pitfall", Branch: "main", Files: []string{"src/a.go"},
		Revision: 1, UpdatedAt: time.Date(2026, 12, 23, 1, 0, 0, 0, time.UTC), Body: body,
	}
}

func TestBrainSnapshotValidationAndStrictDecode(t *testing.T) {
	snapshot := BrainSnapshot{SchemaVersion: 1, Cards: []BrainCard{brainCardFixture("a-1", "Prefer explicit errors")}}
	if err := snapshot.Validate(); err != nil {
		t.Fatalf("valid snapshot rejected: %v", err)
	}
	raw, _ := json.Marshal(snapshot)
	if got, err := DecodeBrainSnapshot(raw); err != nil || len(got.Cards) != 1 || got.Cards[0].ID != "a-1" {
		t.Fatalf("DecodeBrainSnapshot = %+v err=%v", got, err)
	}
	if _, err := DecodeBrainSnapshot([]byte(strings.TrimSuffix(string(raw), "}") + `,"extra":1}`)); err == nil {
		t.Fatal("unknown snapshot field accepted")
	}

	bad := snapshot
	bad.Cards = nil
	if bad.Validate() == nil {
		t.Fatal("nil cards accepted")
	}
	dup := BrainSnapshot{SchemaVersion: 1, Cards: []BrainCard{brainCardFixture("a", "x"), brainCardFixture("a", "y")}}
	if dup.Validate() == nil {
		t.Fatal("duplicate card ids accepted")
	}
	tooMany := BrainSnapshot{SchemaVersion: 1, Cards: make([]BrainCard, 0, MaxBrainCards+1)}
	for i := 0; i <= MaxBrainCards; i++ {
		tooMany.Cards = append(tooMany.Cards, brainCardFixture("c"+strings.Repeat("a", i), "body"))
	}
	if tooMany.Validate() == nil {
		t.Fatal("over-limit card count accepted")
	}

	for name, mutate := range map[string]func(*BrainCard){
		"id":       func(c *BrainCard) { c.ID = "Bad ID" },
		"kind":     func(c *BrainCard) { c.Kind = "guess" },
		"title":    func(c *BrainCard) { c.Title = "line\nbreak" },
		"branch":   func(c *BrainCard) { c.Branch = "bad\tbranch" },
		"files":    func(c *BrainCard) { c.Files = []string{"../escape"} },
		"revision": func(c *BrainCard) { c.Revision = 0 },
		"time":     func(c *BrainCard) { c.UpdatedAt = time.Time{} },
		"body":     func(c *BrainCard) { c.Body = strings.Repeat("x", MaxBrainCardBytes+1) },
	} {
		card := brainCardFixture("a-1", "ok")
		mutate(&card)
		bad := BrainSnapshot{SchemaVersion: 1, Cards: []BrainCard{card}}
		if bad.Validate() == nil {
			t.Fatalf("invalid card %s accepted", name)
		}
	}
}

func TestBrainSyncViewAndConflict(t *testing.T) {
	view := BrainSyncView{
		ProjectID: "fixture-project", ProjectSlug: "github.com-16deng-bean-agent", Revision: 2,
		UpdatedAt: time.Date(2026, 12, 23, 1, 0, 0, 0, time.UTC),
		Payload:   BrainSnapshot{SchemaVersion: 1, Cards: []BrainCard{brainCardFixture("a", "body")}},
	}
	if err := view.Validate("fixture-project"); err != nil {
		t.Fatalf("valid view rejected: %v", err)
	}
	if err := view.Validate("other-project"); err == nil {
		t.Fatal("mismatched view project accepted")
	}
	badSlug := view
	badSlug.ProjectSlug = "../escape"
	if badSlug.Validate("fixture-project") == nil {
		t.Fatal("unsafe slug accepted")
	}
	conflict := &BrainSyncConflict{Current: view}
	if !errors.Is(conflict, Stale) || conflict.Error() != string(Stale) || conflict.Current.Revision != 2 {
		t.Fatalf("conflict error contract broken: %v", conflict)
	}
	write := BrainSyncWrite{ProjectSlug: "proj-slug", Payload: view.Payload}
	if err := write.Validate(); err != nil {
		t.Fatalf("valid write rejected: %v", err)
	}
	write.ProjectSlug = "Bad Slug"
	if write.Validate() == nil {
		t.Fatal("invalid write slug accepted")
	}
}
