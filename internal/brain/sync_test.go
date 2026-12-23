package brain

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/16deng/bean-agent/internal/domain"
)

type fakeBrainRemote struct {
	mu   sync.Mutex
	view *domain.BrainSyncView
	now  time.Time
	puts int
	gets int
}

func cloneBrainCard(c domain.BrainCard) domain.BrainCard {
	c.Files = append([]string(nil), c.Files...)
	return c
}

func cloneBrainSnapshot(s domain.BrainSnapshot) domain.BrainSnapshot {
	out := domain.BrainSnapshot{SchemaVersion: s.SchemaVersion, Cards: make([]domain.BrainCard, 0, len(s.Cards))}
	for _, c := range s.Cards {
		out.Cards = append(out.Cards, cloneBrainCard(c))
	}
	return out
}

func cloneBrainView(v domain.BrainSyncView) domain.BrainSyncView {
	v.Payload = cloneBrainSnapshot(v.Payload)
	return v
}

func (f *fakeBrainRemote) GetBrain(_ context.Context, projectID string) (domain.BrainSyncView, error) {
	if !domain.ValidProjectID(projectID) {
		return domain.BrainSyncView{}, domain.Invalid
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.gets++
	if f.view == nil {
		return domain.BrainSyncView{}, domain.Missing
	}
	if f.view.ProjectID != projectID {
		return domain.BrainSyncView{}, domain.Missing
	}
	return cloneBrainView(*f.view), nil
}

func (f *fakeBrainRemote) PutBrain(_ context.Context, projectID string, expected int, slug string, snapshot domain.BrainSnapshot) (domain.BrainSyncView, error) {
	if !domain.ValidProjectID(projectID) || expected < 0 || !domain.ValidBrainSyncSlug(slug) || snapshot.Validate() != nil {
		return domain.BrainSyncView{}, domain.Invalid
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	now := f.now.Add(time.Duration(f.puts+1) * time.Second).UTC()
	if f.view == nil {
		if expected != 0 {
			return domain.BrainSyncView{}, domain.Missing
		}
		f.puts++
		f.view = &domain.BrainSyncView{
			ProjectID: projectID, ProjectSlug: slug, Revision: 1, UpdatedAt: now,
			Payload: cloneBrainSnapshot(snapshot),
		}
		return cloneBrainView(*f.view), nil
	}
	if f.view.ProjectID != projectID {
		return domain.BrainSyncView{}, domain.Missing
	}
	if expected != f.view.Revision {
		return domain.BrainSyncView{}, &domain.BrainSyncConflict{Current: cloneBrainView(*f.view)}
	}
	f.puts++
	f.view.Revision++
	f.view.ProjectSlug = slug
	f.view.UpdatedAt = now
	f.view.Payload = cloneBrainSnapshot(snapshot)
	return cloneBrainView(*f.view), nil
}

func (f *fakeBrainRemote) seed(projectID, slug string, snapshot domain.BrainSnapshot) {
	f.mu.Lock()
	defer f.mu.Unlock()
	rev := 1
	if f.view != nil {
		rev = f.view.Revision + 1
	}
	f.view = &domain.BrainSyncView{
		ProjectID: projectID, ProjectSlug: slug, Revision: rev,
		UpdatedAt: f.now.Add(time.Duration(rev) * time.Minute).UTC(),
		Payload:   cloneBrainSnapshot(snapshot),
	}
}

func (f *fakeBrainRemote) remoteBody(projectID, id string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.view == nil || f.view.ProjectID != projectID {
		return ""
	}
	for _, c := range f.view.Payload.Cards {
		if c.ID == id {
			return c.Body
		}
	}
	return ""
}

func (f *fakeBrainRemote) remoteRevision(projectID string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.view == nil || f.view.ProjectID != projectID {
		return 0
	}
	return f.view.Revision
}

func newSyncStore(t *testing.T) *Store {
	t.Helper()
	return NewStore(t.TempDir())
}

func saveSyncCard(t *testing.T, store *Store, id, body string, now time.Time) {
	t.Helper()
	err := store.SaveCard(Card{
		ID: id, Title: "Card " + id, Kind: KindPitfall, Revision: 1, UpdatedAt: now, Body: body,
	})
	if err != nil {
		t.Fatalf("SaveCard %s: %v", id, err)
	}
}

func wireCard(store *Store, id, body string, now time.Time) domain.BrainCard {
	return domain.BrainCard{
		ID: id, Title: "Card " + id, Kind: "pitfall", Revision: 1, UpdatedAt: now, Body: body,
	}
}

func TestBrainSyncPushUpToDateAndLocalEditPush(t *testing.T) {
	ctx := t.Context()
	const project = "fixture-project"
	now := time.Date(2026, 12, 23, 3, 0, 0, 0, time.UTC)
	store := newSyncStore(t)
	remote := &fakeBrainRemote{now: now}
	saveSyncCard(t, store, "pitfall-a", "local body", now)

	res, err := store.Sync(ctx, project, remote, now)
	if err != nil || res.Status != SyncStatusPushed || res.Revision != 1 || res.Conflict != nil {
		t.Fatalf("first Sync = %+v err=%v", res, err)
	}
	if remote.remoteBody(project, "pitfall-a") != "local body" || remote.remoteRevision(project) != 1 {
		t.Fatalf("remote not seeded: rev=%d body=%q", remote.remoteRevision(project), remote.remoteBody(project, "pitfall-a"))
	}
	res, err = store.Sync(ctx, project, remote, now)
	if err != nil || res.Status != SyncStatusUpToDate || res.Revision != 1 {
		t.Fatalf("no-op Sync = %+v err=%v", res, err)
	}

	saveSyncCard(t, store, "pitfall-a", "local body v2", now.Add(time.Minute))
	res, err = store.Sync(ctx, project, remote, now.Add(time.Minute))
	if err != nil || res.Status != SyncStatusPushed || res.Revision != 2 {
		t.Fatalf("local edit Sync = %+v err=%v", res, err)
	}
	if remote.remoteBody(project, "pitfall-a") != "local body v2" {
		t.Fatalf("local edit not pushed: %q", remote.remoteBody(project, "pitfall-a"))
	}
}

func TestBrainSyncPullOnFreshMachineAndRemoteChange(t *testing.T) {
	ctx := t.Context()
	const project = "fixture-project"
	now := time.Date(2026, 12, 23, 4, 0, 0, 0, time.UTC)
	store := newSyncStore(t)
	remote := &fakeBrainRemote{now: now}
	remote.seed(project, "fixture-slug", domain.BrainSnapshot{
		SchemaVersion: 1, Cards: []domain.BrainCard{wireCard(store, "pitfall-a", "from other machine", now)},
	})

	res, err := store.Sync(ctx, project, remote, now)
	if err != nil || res.Status != SyncStatusPulled || res.Revision != 1 {
		t.Fatalf("fresh pull Sync = %+v err=%v", res, err)
	}
	card, ok, err := store.GetCard("pitfall-a")
	if err != nil || !ok || card.Body != "from other machine" {
		t.Fatalf("pulled card = %+v ok=%v err=%v", card, ok, err)
	}
	res, err = store.Sync(ctx, project, remote, now)
	if err != nil || res.Status != SyncStatusUpToDate || res.Revision != 1 {
		t.Fatalf("post-pull Sync = %+v err=%v", res, err)
	}

	// Another machine pushes an updated card plus a new card; no local edits.
	remote.seed(project, "fixture-slug", domain.BrainSnapshot{
		SchemaVersion: 1, Cards: []domain.BrainCard{
			wireCard(store, "pitfall-a", "from other machine v2", now),
			wireCard(store, "pitfall-b", "new remote card", now),
		},
	})
	res, err = store.Sync(ctx, project, remote, now)
	if err != nil || res.Status != SyncStatusPulled || res.Revision != 2 {
		t.Fatalf("remote-change pull Sync = %+v err=%v", res, err)
	}
	cards, err := store.ListCards()
	if err != nil || len(cards) != 2 {
		t.Fatalf("pulled cards = %+v err=%v", cards, err)
	}
	if card, _, _ := store.GetCard("pitfall-a"); card.Body != "from other machine v2" {
		t.Fatalf("remote card update not pulled: %+v", card)
	}
	if card, _, _ := store.GetCard("pitfall-b"); card.Body != "new remote card" {
		t.Fatalf("remote new card not pulled: %+v", card)
	}
}

func TestBrainSyncConflictQueuesPendingAndNeverOverwritesLocal(t *testing.T) {
	ctx := t.Context()
	const project = "fixture-project"
	now := time.Date(2026, 12, 23, 5, 0, 0, 0, time.UTC)
	store := newSyncStore(t)
	remote := &fakeBrainRemote{now: now}
	saveSyncCard(t, store, "pitfall-a", "base body", now)
	if res, err := store.Sync(ctx, project, remote, now); err != nil || res.Status != SyncStatusPushed {
		t.Fatalf("base push = %+v err=%v", res, err)
	}

	// Local edit + local-only card.
	saveSyncCard(t, store, "pitfall-a", "local body", now.Add(time.Minute))
	saveSyncCard(t, store, "pitfall-c", "local only card", now.Add(time.Minute))
	// Remote edit + remote-only card concurrently.
	remote.mu.Lock()
	if remote.view != nil {
		remote.view.Payload = domain.BrainSnapshot{
			SchemaVersion: 1, Cards: []domain.BrainCard{
				wireCard(store, "pitfall-a", "remote body", now),
				wireCard(store, "pitfall-b", "remote only card", now),
			},
		}
		remote.view.Revision = 2
		remote.view.UpdatedAt = now.Add(2 * time.Minute)
	}
	remote.mu.Unlock()

	res, err := store.Sync(ctx, project, remote, now.Add(2*time.Minute))
	if err != nil || res.Status != SyncStatusConflict || res.Revision != 2 || res.Conflict == nil || res.PendingAdded != 2 {
		t.Fatalf("conflict Sync = %+v err=%v", res, err)
	}
	if card, _, _ := store.GetCard("pitfall-a"); card.Body != "local body" {
		t.Fatalf("conflict overwrote local card: %+v", card)
	}
	if remote.remoteBody(project, "pitfall-a") != "remote body" || remote.remoteRevision(project) != 2 {
		t.Fatalf("conflict overwrote remote data: rev=%d body=%q", remote.remoteRevision(project), remote.remoteBody(project, "pitfall-a"))
	}
	pending, err := store.LoadPending()
	if err != nil || len(pending) != 2 {
		t.Fatalf("pending queue = %+v err=%v", pending, err)
	}
	actions := map[string]string{}
	for _, item := range pending {
		actions[item.ID] = item.Action
	}
	if actions["pitfall-a"] != "merge" || actions["pitfall-b"] != "new" {
		t.Fatalf("pending actions = %+v", actions)
	}

	// Repeating Sync without local changes does not duplicate queue entries.
	res, err = store.Sync(ctx, project, remote, now.Add(3*time.Minute))
	if err != nil || res.Status != SyncStatusConflict || res.PendingAdded != 0 {
		t.Fatalf("repeated conflict Sync = %+v err=%v", res, err)
	}
	if again, _ := store.LoadPending(); len(again) != 2 {
		t.Fatalf("repeated conflict duplicated pending: %+v", again)
	}

	// User approves both conflict items, then the next Sync pushes the merged
	// local result guarded by the observed remote revision.
	for _, item := range pending {
		if _, err := store.ApprovePending(item, now.Add(4*time.Minute)); err != nil {
			t.Fatalf("ApprovePending %+v: %v", item, err)
		}
	}
	if err := store.SavePending(nil); err != nil {
		t.Fatal(err)
	}
	res, err = store.Sync(ctx, project, remote, now.Add(5*time.Minute))
	if err != nil || res.Status != SyncStatusPushed || res.Revision != 3 || res.Conflict != nil {
		t.Fatalf("resolved conflict Sync = %+v err=%v", res, err)
	}
	merged, ok, err := store.GetCard("pitfall-a")
	if err != nil || !ok || !strings.Contains(merged.Body, "local body") || !strings.Contains(merged.Body, "remote body") {
		t.Fatalf("merged local card = %+v ok=%v err=%v", merged, ok, err)
	}
	if card, ok, _ := store.GetCard("pitfall-c"); !ok || card.Body != "local only card" {
		t.Fatalf("local-only card lost: %+v ok=%v", card, ok)
	}
	if remote.remoteBody(project, "pitfall-b") != "remote only card" || remote.remoteRevision(project) != 3 {
		t.Fatalf("remote after resolve: rev=%d b=%q", remote.remoteRevision(project), remote.remoteBody(project, "pitfall-b"))
	}
	if !strings.Contains(remote.remoteBody(project, "pitfall-a"), "local body") ||
		!strings.Contains(remote.remoteBody(project, "pitfall-a"), "remote body") {
		t.Fatalf("remote merged card = %q", remote.remoteBody(project, "pitfall-a"))
	}
	res, err = store.Sync(ctx, project, remote, now.Add(6*time.Minute))
	if err != nil || res.Status != SyncStatusUpToDate || res.Revision != 3 {
		t.Fatalf("final Sync = %+v err=%v", res, err)
	}
}

func TestBrainSyncFreshBothSidesConflictKeepsLocal(t *testing.T) {
	ctx := t.Context()
	const project = "fixture-project"
	now := time.Date(2026, 12, 23, 6, 0, 0, 0, time.UTC)
	store := newSyncStore(t)
	remote := &fakeBrainRemote{now: now}
	saveSyncCard(t, store, "pitfall-local", "local fresh", now)
	remote.seed(project, "fixture-slug", domain.BrainSnapshot{
		SchemaVersion: 1, Cards: []domain.BrainCard{wireCard(store, "pitfall-remote", "remote fresh", now)},
	})
	res, err := store.Sync(ctx, project, remote, now)
	if err != nil || res.Status != SyncStatusConflict || res.PendingAdded != 1 || res.Conflict == nil || res.Conflict.Revision != 1 {
		t.Fatalf("fresh conflict Sync = %+v err=%v", res, err)
	}
	if card, ok, _ := store.GetCard("pitfall-local"); !ok || card.Body != "local fresh" {
		t.Fatalf("fresh conflict lost local card: %+v ok=%v", card, ok)
	}
	if remote.remoteRevision(project) != 1 || remote.remoteBody(project, "pitfall-remote") != "remote fresh" {
		t.Fatalf("fresh conflict modified remote: rev=%d", remote.remoteRevision(project))
	}
	pending, _ := store.LoadPending()
	if len(pending) != 1 || pending[0].Action != "new" || pending[0].ID != "pitfall-remote" {
		t.Fatalf("fresh conflict pending = %+v", pending)
	}
}

func TestBrainSyncValidatesInputsAndRemoteErrors(t *testing.T) {
	ctx := t.Context()
	store := newSyncStore(t)
	remote := &fakeBrainRemote{}
	if _, err := store.Sync(ctx, "BAD PROJECT", remote, time.Now()); !errors.Is(err, domain.Invalid) {
		t.Fatalf("invalid project err = %v", err)
	}
	if _, err := store.Sync(ctx, "fixture-project", nil, time.Now()); !errors.Is(err, domain.Invalid) {
		t.Fatalf("nil remote err = %v", err)
	}
	var nilStore *Store
	if _, err := nilStore.Sync(ctx, "fixture-project", remote, time.Now()); !errors.Is(err, domain.Invalid) {
		t.Fatalf("nil store err = %v", err)
	}
}
