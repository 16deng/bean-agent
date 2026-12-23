package workerengine

import (
	"context"
	"errors"
	"testing"
)

type fakeWarmSession struct {
	probes      int
	validates   []WarmTarget
	probeErr    error
	validateErr error
	closes      int
}

func (s *fakeWarmSession) Probe(context.Context) error {
	s.probes++
	return s.probeErr
}

func (s *fakeWarmSession) Validate(_ context.Context, target WarmTarget) error {
	s.validates = append(s.validates, target)
	return s.validateErr
}

func (s *fakeWarmSession) Close() error {
	s.closes++
	return nil
}

type fakeWarmDriver struct {
	starts int
	opts   []WarmStartOptions
	sess   *fakeWarmSession
	err    error
}

func (d *fakeWarmDriver) Start(_ context.Context, opts WarmStartOptions) (WarmSession, error) {
	d.starts++
	d.opts = append(d.opts, opts)
	if d.err != nil {
		return nil, d.err
	}
	if d.sess == nil {
		d.sess = &fakeWarmSession{}
	}
	return d.sess, nil
}

func warmTargetFixture() WarmTarget {
	return WarmTarget{
		ProjectID: "fixture-project", RepoRoot: "/repo", Workspace: "/repo",
		Harness: "codex", Model: "gpt-5", Permissions: "worker",
	}
}

func TestWarmPoolDisabledByDefaultAndHonestFallback(t *testing.T) {
	var zero WarmPool
	if zero.Enabled() || zero.Capacity() != 1 {
		t.Fatalf("zero pool enabled=%v capacity=%d", zero.Enabled(), zero.Capacity())
	}
	if err := zero.Prewarm(t.Context(), WarmStartOptions{Harness: "codex"}); err != nil {
		t.Fatalf("disabled Prewarm err=%v", err)
	}
	if sess, ok := zero.Acquire(t.Context(), warmTargetFixture()); ok || sess != nil {
		t.Fatalf("disabled Acquire returned %v %v", sess, ok)
	}

	disabled := DisabledWarmPool()
	if disabled.Enabled() {
		t.Fatal("DisabledWarmPool enabled")
	}

	pool := NewWarmPool(nil)
	if !pool.Enabled() {
		t.Fatal("explicit pool not enabled")
	}
	if err := pool.Prewarm(t.Context(), WarmStartOptions{Harness: "codex"}); !errors.Is(err, ErrWarmUnsupported) {
		t.Fatalf("nil driver Prewarm err=%v", err)
	}
	if sess, ok := pool.Acquire(t.Context(), warmTargetFixture()); ok || sess != nil {
		t.Fatal("nil driver acquire should fall back cold")
	}
	if stats := pool.Stats(); stats.Hits != 0 || stats.Discards != 0 || stats.Ready || stats.Capacity != 1 {
		t.Fatalf("nil driver stats=%+v", stats)
	}
}

func TestWarmPoolSingleSlotValidateAndDiscard(t *testing.T) {
	driver := &fakeWarmDriver{}
	pool := NewWarmPool(driver)
	defer pool.Close()

	opts := WarmStartOptions{Harness: "codex", Model: "gpt-5"}
	if err := pool.Prewarm(t.Context(), opts); err != nil {
		t.Fatal(err)
	}
	// Capacity is locked to one: a second prewarm never starts a second session.
	if err := pool.Prewarm(t.Context(), opts); err != nil {
		t.Fatal(err)
	}
	if driver.starts != 1 || len(driver.opts) != 1 || driver.opts[0] != opts {
		t.Fatalf("prewarm starts=%d opts=%+v", driver.starts, driver.opts)
	}
	if stats := pool.Stats(); stats.Preloads != 1 || !stats.Ready || !stats.DriverReady || stats.Capacity != 1 {
		t.Fatalf("prewarm stats=%+v", stats)
	}

	// Matching claim probes and validates then returns the session.
	target := warmTargetFixture()
	var got WarmTarget
	driver.sess = &fakeWarmSession{}
	// Replace the slot's session with an inspectable one through Prewarm's driver.
	// (The original slot is already present, so discard it first via Close below.)
	pool.Close()
	pool = NewWarmPool(driver)
	sess := &fakeWarmSession{}
	driver.sess = sess
	if err := pool.Prewarm(t.Context(), opts); err != nil {
		t.Fatal(err)
	}
	acquired, ok := pool.Acquire(t.Context(), target)
	if !ok || acquired != sess || sess.probes != 1 || len(sess.validates) != 1 {
		t.Fatalf("Acquire ok=%v acquired=%v probes=%d validates=%d", ok, acquired, sess.probes, len(sess.validates))
	}
	got = sess.validates[0]
	if got != target {
		t.Fatalf("validated target=%+v want=%+v", got, target)
	}
	if sess.closes != 0 {
		t.Fatal("matching session was closed on acquire")
	}
	if stats := pool.Stats(); stats.Hits != 1 || stats.Ready {
		t.Fatalf("after hit stats=%+v", stats)
	}
	if sess2, ok := pool.Acquire(t.Context(), target); ok || sess2 != nil {
		t.Fatal("second acquire should miss after single-slot consumption")
	}

	// Mismatch discards the session and falls back to cold start.
	driver.sess = &fakeWarmSession{validateErr: errors.New("model mismatch")}
	if err := pool.Prewarm(t.Context(), opts); err != nil {
		t.Fatalf("prewarm mismatch session: %v", err)
	}
	badTarget := target
	badTarget.Model = "other-model"
	if sess3, ok := pool.Acquire(t.Context(), badTarget); ok || sess3 != nil {
		t.Fatal("mismatched warm session acquired")
	}
	if driver.sess.closes != 1 {
		t.Fatalf("mismatched session closes=%d", driver.sess.closes)
	}
	if stats := pool.Stats(); stats.Discards != 1 || stats.Ready {
		t.Fatalf("after discard stats=%+v", stats)
	}

	// Probe failure also discards immediately.
	driver.sess = &fakeWarmSession{probeErr: errors.New("dead")}
	if err := pool.Prewarm(t.Context(), opts); err != nil {
		t.Fatal(err)
	}
	if _, ok := pool.Acquire(t.Context(), target); ok {
		t.Fatal("dead warm session acquired")
	}
	if driver.sess.closes != 1 {
		t.Fatalf("dead session closes=%d", driver.sess.closes)
	}
	if stats := pool.Stats(); stats.Discards != 2 {
		t.Fatalf("after dead session stats=%+v", stats)
	}

	// Invalid target never consumes a ready slot.
	driver.sess = &fakeWarmSession{}
	if err := pool.Prewarm(t.Context(), opts); err != nil {
		t.Fatal(err)
	}
	invalid := target
	invalid.Workspace = ""
	if _, ok := pool.Acquire(t.Context(), invalid); ok {
		t.Fatal("invalid target acquired")
	}
	if stats := pool.Stats(); !stats.Ready || driver.sess.probes != 0 {
		t.Fatalf("invalid target consumed slot: stats=%+v probes=%d", stats, driver.sess.probes)
	}
	pool.Close()
	if driver.sess.closes != 1 {
		t.Fatalf("Close did not close ready session: closes=%d", driver.sess.closes)
	}
	if _, ok := pool.Acquire(t.Context(), target); ok {
		t.Fatal("closed pool acquired")
	}
}
