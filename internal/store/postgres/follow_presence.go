package postgres

import (
	"context"
	"crypto/subtle"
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

// MainForLocalObservation resolves a persisted term from the separate local
// connection. The producer supplies a credential, never a term or activity.
func (s *Store) MainForLocalObservation(ctx context.Context, bootstrap, presented string) (domain.Coordinator, error) {
	main, active, seeded, err := currentMain(ctx, s.Pool, bootstrap)
	if err != nil {
		return domain.Coordinator{}, err
	}
	if !seeded || subtle.ConstantTimeCompare([]byte(presented), []byte(active)) != 1 {
		return domain.Coordinator{}, domain.Denied
	}
	return main, nil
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
