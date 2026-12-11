package postgres

import (
	"context"
	"time"

	"github.com/16deng/bean-agent/internal/domain"
)

// PublishConnection records an authenticated local peer. Its activity flags
// stay unknown until an adapter can observe the terminal lifecycle.
func (o *FollowObserver) PublishConnection(main domain.Coordinator, pid int, challengedAt time.Time) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.sample = domain.FollowObservation{Main: main}
	o.acquired, o.peerPID = challengedAt, pid
}

// LocalObservationMain resolves the persisted term and its proof key for the
// control's local challenge. Neither value comes from the peer.
func (s *Store) LocalObservationMain(ctx context.Context, bootstrap string) (domain.Coordinator, string, error) {
	main, active, seeded, err := currentMain(ctx, s.Pool, bootstrap)
	if err != nil {
		return domain.Coordinator{}, "", err
	}
	if !seeded || !domain.ValidDigest(active) {
		return domain.Coordinator{}, "", domain.Denied
	}
	return main, active, nil
}

func (s *Store) FollowPresence(ctx context.Context, bootstrap string, observer *FollowObserver) (domain.MainPresence, error) {
	main, active, seeded, err := currentMain(ctx, s.Pool, bootstrap)
	if err != nil {
		return domain.MainPresence{}, err
	}
	cred, _ := ctx.Value(mainCredentialKey{}).(mainCredential)
	if cred.presented != "" && cred.presented != active {
		return domain.MainPresence{}, domain.Denied
	}
	view := domain.MainPresence{Main: main, Connection: "unavailable", Activity: "unknown"}
	if !seeded || observer == nil {
		return view, nil
	}
	observer.mu.Lock()
	defer observer.mu.Unlock()
	now := time.Now()
	if observer.peerPID > 0 && observer.sample.Main == main && freshObservation(observer.acquired, now, now) {
		wall := observer.acquired.UTC().Truncate(time.Microsecond)
		view.Connection, view.Source, view.PID, view.ObservedAt = "connected", observer.source, observer.peerPID, &wall
	}
	return view, nil
}
