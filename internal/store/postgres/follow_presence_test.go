package postgres

import (
	"testing"
	"time"

	"github.com/16deng/bean-agent/internal/domain"
)

func TestFollowObservationClockChanges(t *testing.T) {
	acquired := time.Now()
	for _, tc := range []struct {
		name        string
		elapsed     time.Duration
		wallElapsed time.Duration
		fresh       bool
	}{
		{"recent", time.Second, time.Second, true},
		{"database clock moved back", time.Second, -time.Second, false},
		{"database clock moved forward", time.Second, 10 * time.Second, false},
		{"wall rollback cannot revive a stale observation", domain.FollowObservationMaxAge + time.Nanosecond, time.Second, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wall := acquired.Round(0).Add(tc.wallElapsed)
			if freshObservation(acquired, acquired.Add(tc.elapsed), wall) != tc.fresh {
				t.Fatalf("elapsed %v, wall age %v: want fresh %t", tc.elapsed, tc.wallElapsed, tc.fresh)
			}
		})
	}
}
