package postgres

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/16deng/bean-agent/internal/domain"
)

func brainStoreSnapshot(body string) domain.BrainSnapshot {
	return domain.BrainSnapshot{
		SchemaVersion: 1,
		Cards: []domain.BrainCard{{
			ID: "pitfall-a", Title: "Explicit errors", Kind: "pitfall", Revision: 1,
			UpdatedAt: time.Date(2026, 12, 23, 8, 0, 0, 0, time.UTC), Body: body,
		}},
	}
}

func TestBrainStoreOptimisticLockAndProjectIsolation(t *testing.T) {
	store := newWorkflowPlanStore(t)
	ctx := t.Context()
	if _, err := store.GetBrain(ctx, workflowProject); !errors.Is(err, domain.Missing) {
		t.Fatalf("GetBrain missing err = %v", err)
	}
	if _, err := store.PutBrain(ctx, "main", workflowProject, 0, domain.BrainSyncWrite{Payload: brainStoreSnapshot("x")}); !errors.Is(err, domain.Denied) {
		t.Fatalf("non-owner PutBrain err = %v", err)
	}
	if _, err := store.PutBrain(ctx, "owner", "proj_absent_brain", 0, domain.BrainSyncWrite{Payload: brainStoreSnapshot("x")}); !errors.Is(err, domain.Missing) {
		t.Fatalf("missing project PutBrain err = %v", err)
	}
	write := domain.BrainSyncWrite{ProjectSlug: "fixture-slug", Payload: brainStoreSnapshot("first body")}
	created, err := store.PutBrain(ctx, "owner", workflowProject, 0, write)
	if err != nil || created.Revision != 1 || created.ProjectSlug != "fixture-slug" {
		t.Fatalf("create brain = %+v err=%v", created, err)
	}
	updated, err := store.PutBrain(ctx, "owner", workflowProject, 1, domain.BrainSyncWrite{
		ProjectSlug: "fixture-slug", Payload: brainStoreSnapshot("second body"),
	})
	if err != nil || updated.Revision != 2 || updated.Payload.Cards[0].Body != "second body" {
		t.Fatalf("update brain = %+v err=%v", updated, err)
	}
	_, err = store.PutBrain(ctx, "owner", workflowProject, 1, domain.BrainSyncWrite{
		ProjectSlug: "other-slug", Payload: brainStoreSnapshot("stale body"),
	})
	var conflict *domain.BrainSyncConflict
	if !errors.As(err, &conflict) || conflict.Current.Revision != 2 ||
		conflict.Current.Payload.Cards[0].Body != "second body" || conflict.Current.ProjectSlug != "fixture-slug" {
		t.Fatalf("stale store put = %#v err=%v", conflict, err)
	}
	got, err := store.GetBrain(ctx, workflowProject)
	if err != nil || got.Revision != 2 || got.Payload.Cards[0].Body != "second body" {
		t.Fatalf("GetBrain after conflict = %+v err=%v", got, err)
	}
	if _, err := store.GetBrain(ctx, otherWorkflowProject); !errors.Is(err, domain.Missing) {
		t.Fatalf("other project leaked brain: %v", err)
	}

	// Invalid payloads and over-long content are rejected before the DB write.
	bad := write
	bad.Payload.Cards[0].Files = []string{"../escape"}
	if _, err := store.PutBrain(ctx, "owner", workflowProject, 2, bad); !errors.Is(err, domain.Invalid) {
		t.Fatalf("invalid payload err = %v", err)
	}
	badBody := brainStoreSnapshot(strings.Repeat("x", domain.MaxBrainCardBytes+1))
	if _, err := store.PutBrain(ctx, "owner", workflowProject, 2, domain.BrainSyncWrite{Payload: badBody}); !errors.Is(err, domain.Invalid) {
		t.Fatalf("oversized card err = %v", err)
	}
	if got, err := store.GetBrain(ctx, workflowProject); err != nil || got.Revision != 2 {
		t.Fatalf("invalid puts changed revision: %+v err=%v", got, err)
	}
}
