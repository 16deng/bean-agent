package brain

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/qbase"
)

const syncMetaFilename = "sync.json"

// BrainRemote is the subset of the control client used by central sync.
type BrainRemote interface {
	GetBrain(ctx context.Context, projectID string) (domain.BrainSyncView, error)
	PutBrain(ctx context.Context, projectID string, expectedRevision int, projectSlug string, snapshot domain.BrainSnapshot) (domain.BrainSyncView, error)
}

// SyncStatus values reported by Store.Sync.
const (
	SyncStatusUpToDate = "up_to_date"
	SyncStatusPulled   = "pulled"
	SyncStatusPushed   = "pushed"
	SyncStatusConflict = "conflict"
)

// SyncResult summarizes one optimistic-lock synchronization pass.
type SyncResult struct {
	Status       string                `json:"status"`
	Revision     int                   `json:"revision"`
	PendingAdded int                   `json:"pending_added,omitempty"`
	Conflict     *domain.BrainSyncView `json:"conflict,omitempty"`
}

type syncMeta struct {
	ProjectID           string `json:"project_id,omitempty"`
	Revision            int    `json:"revision"`
	PayloadSHA256       string `json:"payload_sha256,omitempty"`
	ConflictRevision    int    `json:"conflict_revision,omitempty"`
	ConflictSHA256      string `json:"conflict_sha256,omitempty"`
	ConflictLocalSHA256 string `json:"conflict_local_sha256,omitempty"`
}

// ProjectSlug derives the central memory slug from this store's directory.
func (s *Store) ProjectSlug() string {
	if s == nil {
		return ""
	}
	cleaned := filepath.Clean(s.dir)
	base := filepath.Base(cleaned)
	if base == qbase.BeanSubdir {
		base = filepath.Base(filepath.Dir(cleaned))
	}
	if base == "." || base == string(filepath.Separator) || !domain.ValidBrainSyncSlug(base) {
		return ""
	}
	return base
}

func emptyBrainSnapshot() domain.BrainSnapshot {
	return domain.BrainSnapshot{SchemaVersion: 1, Cards: []domain.BrainCard{}}
}

// canonicalSnapshot normalizes content the same way card files round-trip so
// cross-machine digests stay stable.
func canonicalSnapshot(snapshot domain.BrainSnapshot) domain.BrainSnapshot {
	out := domain.BrainSnapshot{SchemaVersion: snapshot.SchemaVersion, Cards: make([]domain.BrainCard, 0, len(snapshot.Cards))}
	for _, card := range snapshot.Cards {
		card.Title = strings.TrimSpace(card.Title)
		card.Branch = strings.TrimSpace(card.Branch)
		if len(card.Files) > 0 {
			files := make([]string, 0, len(card.Files))
			for _, f := range card.Files {
				files = append(files, strings.TrimSpace(f))
			}
			if len(files) == 0 {
				files = nil
			}
			card.Files = files
		}
		body := strings.ReplaceAll(card.Body, "\r\n", "\n")
		card.Body = strings.Trim(body, "\n")
		card.UpdatedAt = card.UpdatedAt.UTC().Truncate(time.Second)
		out.Cards = append(out.Cards, card)
	}
	sort.Slice(out.Cards, func(i, j int) bool { return out.Cards[i].ID < out.Cards[j].ID })
	return out
}

// snapshotDigest hashes semantic content only (ignoring per-card revision and
// timestamp so concurrent identical content is never treated as a conflict).
func snapshotDigest(snapshot domain.BrainSnapshot) string {
	canonical := canonicalSnapshot(snapshot)
	type digestCard struct {
		ID     string   `json:"id"`
		Title  string   `json:"title"`
		Kind   string   `json:"kind"`
		Branch string   `json:"branch,omitempty"`
		Files  []string `json:"files,omitempty"`
		Body   string   `json:"body"`
	}
	cards := make([]digestCard, 0, len(canonical.Cards))
	for _, c := range canonical.Cards {
		cards = append(cards, digestCard{ID: c.ID, Title: c.Title, Kind: c.Kind, Branch: c.Branch, Files: c.Files, Body: c.Body})
	}
	raw, _ := json.Marshal(struct {
		SchemaVersion int          `json:"schema_version"`
		Cards         []digestCard `json:"cards"`
	}{SchemaVersion: canonical.SchemaVersion, Cards: cards})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func brainCardContentEqual(a, b domain.BrainCard) bool {
	if a.ID != b.ID || strings.TrimSpace(a.Title) != strings.TrimSpace(b.Title) ||
		a.Kind != b.Kind || strings.TrimSpace(a.Branch) != strings.TrimSpace(b.Branch) ||
		strings.Trim(strings.ReplaceAll(a.Body, "\r\n", "\n"), "\n") != strings.Trim(strings.ReplaceAll(b.Body, "\r\n", "\n"), "\n") {
		return false
	}
	if len(a.Files) != len(b.Files) {
		return false
	}
	for i := range a.Files {
		if strings.TrimSpace(a.Files[i]) != strings.TrimSpace(b.Files[i]) {
			return false
		}
	}
	return true
}

// ExportBrainSnapshot returns the bounded wire snapshot of active cards.
func (s *Store) ExportBrainSnapshot() (domain.BrainSnapshot, error) {
	cards, err := s.ListCards()
	if err != nil {
		return domain.BrainSnapshot{}, err
	}
	snapshot := domain.BrainSnapshot{SchemaVersion: 1, Cards: make([]domain.BrainCard, 0, len(cards))}
	for _, card := range cards {
		rev := card.Revision
		if rev < 1 {
			rev = 1
		}
		snapshot.Cards = append(snapshot.Cards, domain.BrainCard{
			ID: card.ID, Title: card.Title, Kind: string(card.Kind), Branch: card.Branch,
			Files: append([]string(nil), card.Files...), Revision: rev,
			UpdatedAt: card.UpdatedAt.UTC().Truncate(time.Second), Body: card.Body,
		})
	}
	snapshot = canonicalSnapshot(snapshot)
	if err := snapshot.Validate(); err != nil {
		return domain.BrainSnapshot{}, err
	}
	return snapshot, nil
}

func (s *Store) validateSnapshotForImport(snapshot domain.BrainSnapshot) ([]Card, error) {
	if snapshot.Validate() != nil {
		return nil, domain.Invalid
	}
	canonical := canonicalSnapshot(snapshot)
	cards := make([]Card, 0, len(canonical.Cards))
	for _, wire := range canonical.Cards {
		card := Card{
			ID: wire.ID, Title: wire.Title, Kind: CardKind(wire.Kind), Branch: wire.Branch,
			Files: append([]string(nil), wire.Files...), Revision: wire.Revision,
			UpdatedAt: wire.UpdatedAt.UTC(), Body: wire.Body,
		}
		if _, err := RenderCard(card); err != nil {
			return nil, err
		}
		cards = append(cards, card)
	}
	return cards, nil
}

// ImportSnapshot replaces active cards with the snapshot contents. It checks
// every card bound before removing or writing files.
func (s *Store) ImportSnapshot(snapshot domain.BrainSnapshot) error {
	if s == nil {
		return errors.New("brain: nil store")
	}
	remoteCards, err := s.validateSnapshotForImport(snapshot)
	if err != nil {
		return err
	}
	existing, err := s.ListCards()
	if err != nil {
		return err
	}
	keep := make(map[string]bool, len(remoteCards))
	for _, card := range remoteCards {
		keep[card.ID] = true
	}
	for _, card := range existing {
		if !keep[card.ID] {
			if err := s.DeleteCard(card.ID); err != nil {
				return err
			}
		}
	}
	for _, card := range remoteCards {
		if err := s.SaveCard(card); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) syncMetaPath() string {
	return filepath.Join(s.InboxDir(), syncMetaFilename)
}

func (s *Store) loadSyncMeta() (syncMeta, error) {
	data, err := os.ReadFile(s.syncMetaPath())
	if errors.Is(err, os.ErrNotExist) {
		return syncMeta{}, nil
	}
	if err != nil {
		return syncMeta{}, err
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return syncMeta{}, nil
	}
	var meta syncMeta
	if err := json.Unmarshal(data, &meta); err != nil || meta.Revision < 0 || meta.ConflictRevision < 0 {
		return syncMeta{}, errors.New("brain: invalid sync metadata")
	}
	return meta, nil
}

func (s *Store) saveSyncMeta(meta syncMeta) error {
	if err := os.MkdirAll(s.InboxDir(), 0700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	return atomicWriteFile(s.syncMetaPath(), raw, 0600)
}

// Sync reconciles local active cards with the central Brain snapshot using
// optimistic locking. Remote changes on top of local edits never overwrite
// local cards: they become PendingCard entries in the inbox review drawer.
func (s *Store) Sync(ctx context.Context, projectID string, remote BrainRemote, now time.Time) (SyncResult, error) {
	if s == nil || remote == nil || !domain.ValidProjectID(projectID) {
		return SyncResult{}, domain.Invalid
	}
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	localSnap, err := s.ExportBrainSnapshot()
	if err != nil {
		return SyncResult{}, err
	}
	localDigest := snapshotDigest(localSnap)
	localEmpty := len(localSnap.Cards) == 0

	meta, err := s.loadSyncMeta()
	if err != nil {
		return SyncResult{}, err
	}
	if meta.ProjectID != "" && meta.ProjectID != projectID {
		meta = syncMeta{}
	}
	origMeta := meta
	saveMeta := func(next syncMeta) error {
		if next == origMeta {
			return nil
		}
		if err := s.saveSyncMeta(next); err != nil {
			return err
		}
		origMeta = next
		return nil
	}

	view, getErr := remote.GetBrain(ctx, projectID)
	remoteExists := true
	if errors.Is(getErr, domain.Missing) {
		remoteExists = false
	} else if getErr != nil {
		return SyncResult{}, getErr
	}
	if !remoteExists {
		if localEmpty {
			next := syncMeta{ProjectID: projectID, Revision: 0, PayloadSHA256: localDigest}
			if err := saveMeta(next); err != nil {
				return SyncResult{}, err
			}
			return SyncResult{Status: SyncStatusUpToDate, Revision: 0}, nil
		}
		return s.pushBrain(ctx, remote, projectID, localSnap, localDigest, 0, meta, saveMeta, now)
	}

	remoteSnap := canonicalSnapshot(view.Payload)
	remoteDigest := snapshotDigest(remoteSnap)
	if remoteDigest == localDigest {
		next := syncMeta{ProjectID: projectID, Revision: view.Revision, PayloadSHA256: localDigest}
		if err := saveMeta(next); err != nil {
			return SyncResult{}, err
		}
		return SyncResult{Status: SyncStatusUpToDate, Revision: view.Revision}, nil
	}

	// A fresh local machine with no cards adopts the remote snapshot.
	if localEmpty && meta.Revision == 0 {
		return s.pullBrain(projectID, view, meta, saveMeta)
	}

	cleanBase := meta.ProjectID == projectID && meta.Revision > 0 && localDigest == meta.PayloadSHA256
	remoteAtBase := meta.ProjectID == projectID && meta.Revision > 0 && view.Revision == meta.Revision && remoteDigest == meta.PayloadSHA256

	// Remote moved while local stayed at the synced base: fast-forward pull.
	if cleanBase && !remoteAtBase {
		return s.pullBrain(projectID, view, meta, saveMeta)
	}

	// Only local changed: optimistic push guarded by the synced revision.
	if remoteAtBase && !cleanBase {
		return s.pushBrain(ctx, remote, projectID, localSnap, localDigest, meta.Revision, meta, saveMeta, now)
	}

	// An earlier conflict was recorded against exactly this remote revision.
	if meta.ConflictSHA256 != "" && meta.ConflictRevision == view.Revision && meta.ConflictSHA256 == remoteDigest {
		if meta.ConflictLocalSHA256 == localDigest {
			return SyncResult{Status: SyncStatusConflict, Revision: view.Revision, Conflict: &view}, nil
		}
		// The user resolved/edited local memory after the conflict: push the
		// merged local result guarded by the observed remote revision.
		return s.pushBrain(ctx, remote, projectID, localSnap, localDigest, view.Revision, meta, saveMeta, now)
	}

	return s.recordConflict(localSnap, localDigest, view, meta, saveMeta, now)
}

func (s *Store) pushBrain(ctx context.Context, remote BrainRemote, projectID string, localSnap domain.BrainSnapshot, localDigest string, expected int, meta syncMeta, saveMeta func(syncMeta) error, now time.Time) (SyncResult, error) {
	view, err := remote.PutBrain(ctx, projectID, expected, s.ProjectSlug(), localSnap)
	if err == nil {
		next := syncMeta{ProjectID: projectID, Revision: view.Revision, PayloadSHA256: localDigest}
		if saveErr := saveMeta(next); saveErr != nil {
			return SyncResult{}, saveErr
		}
		return SyncResult{Status: SyncStatusPushed, Revision: view.Revision}, nil
	}
	var conflict *domain.BrainSyncConflict
	if errors.As(err, &conflict) {
		return s.recordConflict(localSnap, localDigest, conflict.Current, meta, saveMeta, now)
	}
	return SyncResult{}, err
}

func (s *Store) pullBrain(projectID string, view domain.BrainSyncView, meta syncMeta, saveMeta func(syncMeta) error) (SyncResult, error) {
	if err := s.ImportSnapshot(view.Payload); err != nil {
		return SyncResult{}, err
	}
	after, err := s.ExportBrainSnapshot()
	if err != nil {
		return SyncResult{}, err
	}
	next := syncMeta{ProjectID: projectID, Revision: view.Revision, PayloadSHA256: snapshotDigest(after)}
	if err := saveMeta(next); err != nil {
		return SyncResult{}, err
	}
	return SyncResult{Status: SyncStatusPulled, Revision: view.Revision}, nil
}

func (s *Store) recordConflict(localSnap domain.BrainSnapshot, localDigest string, view domain.BrainSyncView, meta syncMeta, saveMeta func(syncMeta) error, now time.Time) (SyncResult, error) {
	remoteSnap := canonicalSnapshot(view.Payload)
	remoteDigest := snapshotDigest(remoteSnap)
	if remoteDigest == localDigest {
		next := syncMeta{ProjectID: view.ProjectID, Revision: view.Revision, PayloadSHA256: localDigest}
		if err := saveMeta(next); err != nil {
			return SyncResult{}, err
		}
		return SyncResult{Status: SyncStatusUpToDate, Revision: view.Revision}, nil
	}
	if meta.ProjectID == view.ProjectID && meta.ConflictSHA256 == remoteDigest &&
		meta.ConflictRevision == view.Revision && meta.ConflictLocalSHA256 == localDigest {
		return SyncResult{Status: SyncStatusConflict, Revision: view.Revision, Conflict: &view}, nil
	}
	items := conflictPendingCards(localSnap, remoteSnap, now)
	added := 0
	if len(items) > 0 {
		before, err := s.LoadPending()
		if err != nil {
			return SyncResult{}, err
		}
		after, err := s.AppendPending(items...)
		if err != nil {
			return SyncResult{}, err
		}
		added = len(after) - len(before)
	}
	next := meta
	next.ProjectID = view.ProjectID
	next.ConflictRevision = view.Revision
	next.ConflictSHA256 = remoteDigest
	next.ConflictLocalSHA256 = localDigest
	if err := saveMeta(next); err != nil {
		return SyncResult{}, err
	}
	return SyncResult{Status: SyncStatusConflict, Revision: view.Revision, PendingAdded: added, Conflict: &view}, nil
}

func conflictPendingCards(localSnap, remoteSnap domain.BrainSnapshot, now time.Time) []PendingCard {
	localByID := make(map[string]domain.BrainCard, len(localSnap.Cards))
	for _, card := range localSnap.Cards {
		localByID[card.ID] = card
	}
	items := make([]PendingCard, 0)
	for _, rc := range remoteSnap.Cards {
		lc, exists := localByID[rc.ID]
		action := "new"
		if exists {
			if brainCardContentEqual(lc, rc) {
				continue
			}
			action = "merge"
		}
		item := PendingCard{
			Action: action, ID: rc.ID, Title: rc.Title, Kind: CardKind(rc.Kind),
			Branch: rc.Branch, Files: append([]string(nil), rc.Files...), Body: rc.Body, CreatedAt: now,
		}
		if item.Validate() == nil {
			items = append(items, item)
		}
	}
	sort.Slice(items, func(i, j int) bool { return items[i].ID < items[j].ID })
	return items
}
