package postgres

import (
	"context"
	"errors"
	"math"
	"sync"
	"time"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

// FollowObserver is a single guarded local sample slot. Store never calls
// adapter code under a database lock. Only the separately trusted local
// producer may publish; it must authenticate, serialize and invalidate samples.
// A nil observer disables fresh checks. Do not copy an observer after use.
type FollowObserver struct {
	mu       sync.Mutex
	source   string
	sample   domain.FollowObservation
	acquired time.Time
	peerPID  int
}

func NewFollowObserver(source string) (*FollowObserver, error) {
	if !domain.ValidRequestKey(source) {
		return nil, domain.Invalid
	}
	return &FollowObserver{source: source}, nil
}

// Publish records a newly acquired observation, not a refresh of cached input.
// The producer must call this directly at acquisition, in observation order.
func (o *FollowObserver) Publish(sample domain.FollowObservation) {
	acquired := time.Now()
	o.mu.Lock()
	defer o.mu.Unlock()
	o.sample, o.acquired, o.peerPID = sample, acquired, 0
}

// Invalidate clears the sample for subsequent claims. It serializes with any
// already guarded claim, as does Publish.
func (o *FollowObserver) Invalidate() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.sample, o.acquired, o.peerPID = domain.FollowObservation{}, time.Time{}, 0
}

func freshObservation(acquired, local, wall time.Time) bool {
	// Sub uses monotonic elapsed time for the local pair. The wall checks
	// also reject a sample that the service or database sees as implausible.
	within := func(age time.Duration) bool { return age >= 0 && age <= domain.FollowObservationMaxAge }
	return !acquired.IsZero() && within(local.Sub(acquired)) && within(local.Round(0).Sub(acquired)) && within(wall.Round(0).Sub(acquired))
}

func followPlan(p domain.Plan, revision int, digest string) error {
	if err := p.Authorizes(domain.Selection{Revision: revision, Digest: digest}); err != nil {
		return err
	}
	if *p.ApprovedBy != "owner" || p.ApprovedAt == nil ||
		p.Spec.Follow != domain.FollowVerifyDeliveredOnce || p.Spec.Validate() != nil || p.Spec.Digest() != digest {
		return domain.FollowBlocked
	}
	return nil
}

func readFollowSelection(ctx context.Context, tx pgx.Tx, revision int) (domain.FollowSelection, error) {
	var s domain.FollowSelection
	err := tx.QueryRow(ctx, `SELECT revision,plan_sha256,run_id,selected_by
		FROM bean_follow_selections WHERE revision=$1`, revision).Scan(&s.Revision, &s.Digest, &s.Run, &s.SelectedBy)
	return s, err
}

// SelectFollow records owner opt-in; it neither launches nor verifies work.
// actor must come from service authentication, not the request body.
func (s *Store) SelectFollow(ctx context.Context, actor string, revision int, in domain.FollowSelectionInput) (domain.FollowSelection, error) {
	var out domain.FollowSelection
	if actor != "owner" {
		return out, domain.Denied
	}
	if revision < 1 || revision > math.MaxInt32 || in.Run < 1 || !domain.ValidDigest(in.Digest) {
		return out, domain.Invalid
	}
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := lockThread(ctx, tx); err != nil {
			return err
		}
		p, err := readPlan(ctx, tx, revision)
		if err != nil {
			return err
		}
		if err = followPlan(p, revision, in.Digest); err != nil {
			return err
		}
		prior, err := readFollowSelection(ctx, tx, revision)
		if err == nil {
			if prior.Run != in.Run || prior.Digest != in.Digest {
				return domain.KeyConflict
			}
			out = prior
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		var runRevision int
		err = tx.QueryRow(ctx, `SELECT revision FROM bean_runs WHERE id=$1`, in.Run).Scan(&runRevision)
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.Missing
		}
		if err != nil {
			return err
		}
		if runRevision != revision {
			return domain.Stale
		}
		_, err = tx.Exec(ctx, `INSERT INTO bean_follow_selections(revision,plan_sha256,run_id,selected_by)
			VALUES($1,$2,$3,'owner')`, revision, in.Digest, in.Run)
		if err == nil {
			out = domain.FollowSelection{Revision: revision, Digest: in.Digest, Run: in.Run, SelectedBy: "owner"}
		}
		return err
	})
	if err != nil {
		return domain.FollowSelection{}, err
	}
	return out, nil
}

// ClaimFollow returns a durable receipt and whether it was a historical replay.
// The authenticated main context must contain a nonempty presented digest via
// WithMainCredential. observer is service configuration, not client input.
func (s *Store) ClaimFollow(ctx context.Context, actor string, in domain.FollowClaimInput, observer *FollowObserver) (domain.FollowReceipt, bool, error) {
	var out domain.FollowReceipt
	if in.Revision < 1 || in.Revision > math.MaxInt32 || in.ExpectedEpoch < 1 || in.ExpectedEpoch > math.MaxInt32 ||
		in.ExpectedRun < 0 {
		return out, false, domain.Invalid
	}
	// Keep the local sample guard through commit (or rollback), not just
	// through the transaction callback.
	guarded := false
	defer func() {
		if guarded {
			observer.mu.Unlock()
		}
	}()
	replay := false
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := lockThread(ctx, tx); err != nil {
			return err
		}
		cred, _ := ctx.Value(mainCredentialKey{}).(mainCredential)
		if actor != "main" || !domain.ValidDigest(cred.presented) {
			return domain.Denied
		}
		main, active, seeded, err := currentMain(ctx, tx, cred.bootstrap)
		if err != nil {
			return err
		}
		if cred.presented != active {
			return domain.Denied
		}
		if main.Epoch != in.ExpectedEpoch {
			return domain.Stale
		}
		if !seeded {
			return domain.FollowBlocked
		}

		err = tx.QueryRow(ctx, `SELECT revision,plan_sha256,run_id,attempt_id,candidate_sha256,
			main_name,main_epoch,observation_source,checked_at FROM bean_follow_receipts WHERE revision=$1`, in.Revision).
			Scan(&out.Revision, &out.PlanDigest, &out.Run, &out.Attempt, &out.CandidateDigest,
				&out.MainName, &out.MainEpoch, &out.ObservationSource, &out.CheckedAt)
		if err == nil {
			if in.ExpectedRun != 0 && out.Run != in.ExpectedRun {
				return domain.Stale
			}
			replay = true
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}

		sel, err := readFollowSelection(ctx, tx, in.Revision)
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.FollowBlocked
		}
		if err != nil {
			return err
		}
		if in.ExpectedRun != 0 && sel.Run != in.ExpectedRun {
			return domain.Stale
		}
		p, err := readPlan(ctx, tx, in.Revision)
		if err != nil {
			return err
		}
		if err = followPlan(p, sel.Revision, sel.Digest); err != nil {
			return err
		}
		v, err := lookup(ctx, tx, sel.Run)
		if err != nil {
			return err
		}
		if sel.SelectedBy != "owner" || v.Revision != sel.Revision || v.Spec != p.Spec || !v.active || v.archived ||
			v.RunState != "succeeded" || !domain.ValidRequestKey(v.Attempt) || !domain.ValidDigest(v.OutputHash) {
			return domain.FollowBlocked
		}
		var uncertain bool
		var completions int64
		err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM bean_runs WHERE revision=$1 AND state='needs_check'),
			(SELECT count(*) FROM bean_events WHERE revision=$1 AND run_id=$2 AND kind='delivered' AND actor='worker')`,
			sel.Revision, sel.Run).Scan(&uncertain, &completions)
		if err != nil {
			return err
		}
		if uncertain || completions != 1 {
			return domain.FollowBlocked
		}

		if observer == nil || !observer.mu.TryLock() {
			return domain.FollowObservationBlocked
		}
		guarded = true
		if !domain.ValidRequestKey(observer.source) || observer.acquired.IsZero() || !observer.sample.SafeFor(main) {
			return domain.FollowObservationBlocked
		}
		var now time.Time
		if err = tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
			return err
		}
		if !freshObservation(observer.acquired, time.Now(), now) {
			return domain.FollowObservationBlocked
		}
		if !now.Before(p.ApprovedAt.Add(300 * time.Second)) {
			return domain.FollowBlocked
		}
		if len(v.Candidate) == 0 || len(v.Candidate) > domain.MaxReport || domain.Hash(v.Candidate) != v.OutputHash {
			return domain.BadArtifact
		}
		out = domain.FollowReceipt{Revision: sel.Revision, PlanDigest: sel.Digest, Run: sel.Run,
			Attempt: v.Attempt, CandidateDigest: v.OutputHash, MainName: main.Name,
			MainEpoch: main.Epoch, ObservationSource: observer.source}
		// The same actual PG clock reading gates the insert and stamps it.
		bounded, cancel := context.WithDeadline(ctx, observer.acquired.Add(domain.FollowObservationMaxAge))
		defer cancel()
		err = tx.QueryRow(bounded, `WITH stamp AS (SELECT clock_timestamp() AS checked_at)
			INSERT INTO bean_follow_receipts(revision,plan_sha256,run_id,attempt_id,candidate_sha256,
				main_name,main_epoch,observation_source,checked_at)
			SELECT $1,$2,$3,$4,$5,$6,$7,$8,checked_at FROM stamp
			WHERE checked_at < $9::timestamptz + interval '300 seconds'
			  AND checked_at >= $10::timestamptz
			  AND checked_at <= $10::timestamptz + interval '5 seconds'
			RETURNING checked_at`, out.Revision, out.PlanDigest, out.Run, out.Attempt,
			out.CandidateDigest, out.MainName, out.MainEpoch, out.ObservationSource, *p.ApprovedAt, observer.acquired.UTC().Truncate(time.Microsecond)).
			Scan(&out.CheckedAt)
		if errors.Is(bounded.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
			return domain.FollowObservationBlocked
		}
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.FollowBlocked
		}
		return err
	})
	if err != nil {
		return domain.FollowReceipt{}, false, err
	}
	out.Phase = "verified"
	return out, replay, nil
}
