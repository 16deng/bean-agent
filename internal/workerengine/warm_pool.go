package workerengine

import (
	"context"
	"errors"
	"sync"

	"github.com/16deng/bean-agent/internal/domain"
)

// Warm pool capacity is intentionally fixed at one slot and applies only to
// decoupled runtimes (for example Codex app-server or ACP). It is never used
// for the local interactive PTY.
const WarmPoolCapacity = 1

// ErrWarmUnsupported reports that no decoupled runtime driver is attached.
var ErrWarmUnsupported = errors.New("warm pool requires a decoupled runtime driver")

// WarmStartOptions are the only inputs available while prewarming. They
// deliberately contain no project id, task, repository, memory or prompt data:
// an unclaimed warm session never holds business context.
type WarmStartOptions struct {
	Harness string
	Model   string
}

// WarmTarget describes the claimed work that a warm session must match before
// it is handed to execution.
type WarmTarget struct {
	ProjectID   string
	RepoRoot    string
	Workspace   string
	Harness     string
	Model       string
	Permissions string
}

// Validate checks the minimum identity of a claimed target.
func (t WarmTarget) Validate() error {
	if !domain.ValidProjectID(t.ProjectID) || t.RepoRoot == "" || t.Workspace == "" ||
		t.Harness == "" || t.Model == "" || t.Permissions == "" {
		return domain.Invalid
	}
	return nil
}

// WarmSession is one live decoupled runtime connection.
type WarmSession interface {
	// Probe checks that the runtime is alive and responsive.
	Probe(ctx context.Context) error
	// Validate checks the runtime can serve the exact claimed workspace, model
	// and permission scope without leaking data across projects.
	Validate(ctx context.Context, target WarmTarget) error
	Close() error
}

// WarmDriver creates decoupled runtime connections. Implementations are
// supplied only for runtimes that can open a session and send a task later.
type WarmDriver interface {
	Start(ctx context.Context, opts WarmStartOptions) (WarmSession, error)
}

// WarmPoolStats summarizes single-slot pool outcomes.
type WarmPoolStats struct {
	Preloads    int
	Hits        int
	Misses      int
	Discards    int
	Ready       bool
	Capacity    int
	DriverReady bool
}

// WarmPool manages at most one prewarmed session. The zero value is disabled;
// passing a driver enables it explicitly.
type WarmPool struct {
	mu      sync.Mutex
	enabled bool
	driver  WarmDriver

	slot     WarmSession
	closed   bool
	preloads int
	hits     int
	misses   int
	discards int
}

// DisabledWarmPool returns the default-off pool.
func DisabledWarmPool() *WarmPool { return &WarmPool{} }

// NewWarmPool enables a single-slot pool backed by driver. A nil driver is
// allowed and behaves as an honest cold-start fallback (ErrWarmUnsupported).
func NewWarmPool(driver WarmDriver) *WarmPool {
	return &WarmPool{enabled: true, driver: driver}
}

// Capacity always reports the fixed single slot.
func (p *WarmPool) Capacity() int {
	if p == nil {
		return 0
	}
	return WarmPoolCapacity
}

func (p *WarmPool) Enabled() bool {
	return p != nil && p.enabled
}

// Prewarm starts at most one context-free warm session. It never receives
// task, project, repository or memory data.
func (p *WarmPool) Prewarm(ctx context.Context, opts WarmStartOptions) error {
	if p == nil || !p.enabled {
		return nil
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return domain.Unavailable
	}
	if p.slot != nil {
		// Capacity is locked at one; keep the existing warm session.
		p.mu.Unlock()
		return nil
	}
	driver := p.driver
	p.mu.Unlock()
	if driver == nil {
		return ErrWarmUnsupported
	}
	session, err := driver.Start(ctx, opts)
	if err != nil {
		return err
	}
	if session == nil {
		return errors.New("warm driver returned a nil session")
	}
	p.mu.Lock()
	if p.closed || p.slot != nil {
		p.mu.Unlock()
		_ = session.Close()
		return nil
	}
	p.slot = session
	p.preloads++
	p.mu.Unlock()
	return nil
}

// Acquire probes and validates the warm session against target. Any mismatch
// or probe failure discards the session immediately and reports a miss so the
// caller falls back to a cold start.
func (p *WarmPool) Acquire(ctx context.Context, target WarmTarget) (WarmSession, bool) {
	if p == nil || !p.enabled {
		return nil, false
	}
	if target.Validate() != nil {
		p.mu.Lock()
		p.misses++
		p.mu.Unlock()
		return nil, false
	}
	p.mu.Lock()
	if p.closed || p.slot == nil {
		p.misses++
		p.mu.Unlock()
		return nil, false
	}
	session := p.slot
	p.slot = nil
	p.mu.Unlock()

	err := session.Probe(ctx)
	if err == nil {
		err = session.Validate(ctx, target)
	}
	if err != nil {
		_ = session.Close()
		p.mu.Lock()
		p.discards++
		p.misses++
		p.mu.Unlock()
		return nil, false
	}
	p.mu.Lock()
	p.hits++
	p.mu.Unlock()
	return session, true
}

// Stats returns a point-in-time snapshot.
func (p *WarmPool) Stats() WarmPoolStats {
	if p == nil {
		return WarmPoolStats{Capacity: WarmPoolCapacity}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return WarmPoolStats{
		Preloads: p.preloads, Hits: p.hits, Misses: p.misses, Discards: p.discards,
		Ready: p.slot != nil, Capacity: WarmPoolCapacity, DriverReady: p.driver != nil,
	}
}

// Close discards any ready warm session and disables further acquires.
func (p *WarmPool) Close() {
	if p == nil {
		return
	}
	p.mu.Lock()
	session := p.slot
	p.slot = nil
	p.closed = true
	p.mu.Unlock()
	if session != nil {
		_ = session.Close()
	}
}
