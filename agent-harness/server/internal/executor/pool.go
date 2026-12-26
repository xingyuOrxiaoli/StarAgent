package executor

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/xingyuOrxiaoli/StarAgent/internal/contract"
)

// Driver is one controlled browser tab owned by a Pool.
type Driver interface {
	Executor
	EnsureSnapshot(ctx context.Context, taskID, sessionID string) error
	Navigate(ctx context.Context, url string) error
	Close() error
}

// SessionExecutor binds one long-lived tab to a session so consecutive steps
// observe and act on the same DOM state. BindSession reports whether session
// affinity was lost and a fresh tab had to be opened.
type SessionExecutor interface {
	Executor
	BindSession(ctx context.Context, sessionID, startURL string) (rebound bool, err error)
	ReleaseSession(sessionID string)
	SessionBound(sessionID string) bool
}

// DriverFactory creates one new idle driver; onClose releases shared resources
// such as the underlying Chromium process.
type DriverFactory func() (Driver, error)

type sessionEntry struct {
	driver   Driver
	url      string
	lastUsed time.Time
}

// Pool is a bounded pool of browser executors. In cluster mode it keeps a
// session_id -> Driver map so one replica owns a session's tab for its lifetime;
// a new owner after failover reopens the tab and emits SESSION_REBOUND.
type Pool struct {
	factory         DriverFactory
	onClose         func()
	free            chan Driver
	mu              sync.Mutex
	sessions        map[string]*sessionEntry
	closed          bool
	ClusterAffinity bool
	rebinds         int64
}

// NewPoolWithFactory wires a Pool with an injectable Driver factory for tests.
func NewPoolWithFactory(size int, factory DriverFactory, onClose func()) *Pool {
	if size <= 0 {
		size = 1
	}
	return &Pool{
		factory:  factory,
		onClose:  onClose,
		free:     make(chan Driver, size),
		sessions: map[string]*sessionEntry{},
	}
}

func (p *Pool) take(ctx context.Context) (Driver, error) {
	select {
	case d := <-p.free:
		return d, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("browser pool acquire: %w", ctx.Err())
	default:
		if d, err := p.factory(); err == nil {
			return d, nil
		}
		return nil, fmt.Errorf("browser pool exhausted")
	}
}

func (p *Pool) put(d Driver) {
	p.mu.Lock()
	closed := p.closed
	p.mu.Unlock()
	if closed || d == nil {
		if d != nil {
			_ = d.Close()
		}
		return
	}
	select {
	case p.free <- d:
	default:
		_ = d.Close()
	}
}

// acquireDriver returns a tab ready for url. An empty url means the task has no
// start page yet: allocate a fresh blank tab instead of reusing a dirty one so
// the model can navigate via act(goto) without inheriting prior DOM state.
func (p *Pool) acquireDriver(ctx context.Context, url string) (Driver, error) {
	if url == "" {
		return p.factory()
	}
	d, err := p.take(ctx)
	if err != nil {
		return nil, err
	}
	if err := d.Navigate(ctx, url); err != nil {
		p.put(d)
		return nil, err
	}
	return d, nil
}

// BindSession pins a tab to sessionID. Same URL reuses the tab; a different
// URL closes and rebuilds it so stale DOM state never leaks across pages.
// In cluster mode a first bind on a new owner also counts as a rebound.
func (p *Pool) BindSession(ctx context.Context, sessionID, startURL string) (bool, error) {
	url := strings.TrimSpace(startURL)
	if url != "" {
		var err error
		url, err = NormalizeURL(url)
		if err != nil {
			return false, err
		}
	}
	if sessionID == "" {
		sessionID = "default"
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return false, fmt.Errorf("browser pool closed")
	}
	if e, ok := p.sessions[sessionID]; ok {
		if e.url == url {
			e.lastUsed = time.Now()
			p.mu.Unlock()
			return false, nil
		}
		delete(p.sessions, sessionID)
		stale := e.driver
		p.mu.Unlock()
		_ = stale.Close()
		d, err := p.acquireDriver(ctx, url)
		if err != nil {
			return false, err
		}
		p.mu.Lock()
		if p.closed {
			p.mu.Unlock()
			_ = d.Close()
			return false, fmt.Errorf("browser pool closed")
		}
		p.sessions[sessionID] = &sessionEntry{driver: d, url: url, lastUsed: time.Now()}
		p.rebinds++
		p.mu.Unlock()
		return true, nil
	}
	p.mu.Unlock()

	d, err := p.acquireDriver(ctx, url)
	if err != nil {
		return false, err
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		_ = d.Close()
		return false, fmt.Errorf("browser pool closed")
	}
	p.sessions[sessionID] = &sessionEntry{driver: d, url: url, lastUsed: time.Now()}
	rebound := p.ClusterAffinity
	if rebound {
		p.rebinds++
	}
	p.mu.Unlock()
	return rebound, nil
}

// SessionBound reports whether a long-lived tab exists for sessionID.
func (p *Pool) SessionBound(sessionID string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	_, ok := p.sessions[sessionID]
	return ok
}

// ReleaseSession closes the tab bound to sessionID, freeing its slot.
func (p *Pool) ReleaseSession(sessionID string) {
	p.mu.Lock()
	e, ok := p.sessions[sessionID]
	if ok {
		delete(p.sessions, sessionID)
	}
	p.mu.Unlock()
	if ok {
		_ = e.driver.Close()
	}
}

// SweepSessions closes sessions idle longer than maxIdle and returns the count.
func (p *Pool) SweepSessions(maxIdle time.Duration) int {
	if maxIdle <= 0 {
		return 0
	}
	p.mu.Lock()
	var stale []Driver
	now := time.Now()
	for id, e := range p.sessions {
		if now.Sub(e.lastUsed) > maxIdle {
			stale = append(stale, e.driver)
			delete(p.sessions, id)
		}
	}
	p.mu.Unlock()
	for _, d := range stale {
		_ = d.Close()
	}
	return len(stale)
}

// Stats exposes live pool水位 for readiness and metrics.
func (p *Pool) Stats() map[string]any {
	p.mu.Lock()
	defer p.mu.Unlock()
	return map[string]any{
		"sessions":         len(p.sessions),
		"free":             len(p.free),
		"cluster_affinity": p.ClusterAffinity,
		"rebinds":          p.rebinds,
	}
}

// Snapshot implements Executor; bound sessions always reuse their pinned tab.
func (p *Pool) Snapshot(ctx context.Context, taskID, sessionID string) (*contract.PageSnapshot, error) {
	if d, ok := p.bound(sessionID); ok {
		return d.Snapshot(ctx, taskID, sessionID)
	}
	d, err := p.take(ctx)
	if err != nil {
		return nil, err
	}
	defer p.put(d)
	return d.Snapshot(ctx, taskID, sessionID)
}

// Act implements Executor; bound sessions always reuse their pinned tab.
func (p *Pool) Act(ctx context.Context, action contract.Action, taskID, sessionID string) (*contract.PageSnapshot, error) {
	if d, ok := p.bound(sessionID); ok {
		if err := d.EnsureSnapshot(ctx, taskID, sessionID); err != nil {
			return nil, err
		}
		return d.Act(ctx, action, taskID, sessionID)
	}
	d, err := p.take(ctx)
	if err != nil {
		return nil, err
	}
	defer p.put(d)
	if err := d.EnsureSnapshot(ctx, taskID, sessionID); err != nil {
		return nil, err
	}
	return d.Act(ctx, action, taskID, sessionID)
}

func (p *Pool) bound(sessionID string) (Driver, bool) {
	if sessionID == "" {
		sessionID = "default"
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if e, ok := p.sessions[sessionID]; ok {
		e.lastUsed = time.Now()
		return e.driver, true
	}
	return nil, false
}

// Close shuts down all bound sessions and the underlying browser.
func (p *Pool) Close() {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.closed = true
	stale := make([]Driver, 0, len(p.sessions))
	for id, e := range p.sessions {
		stale = append(stale, e.driver)
		delete(p.sessions, id)
	}
	p.mu.Unlock()
	close(p.free)
	for _, d := range stale {
		_ = d.Close()
	}
	if p.onClose != nil {
		p.onClose()
	}
}

var (
	_ Executor        = (*Pool)(nil)
	_ SessionExecutor = (*Pool)(nil)
)
