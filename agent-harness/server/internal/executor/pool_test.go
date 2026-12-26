package executor

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xingyuOrxiaoli/StarAgent/internal/contract"
)

type fakeDriver struct {
	id        int
	url       string
	snaps     atomic.Int64
	acts      atomic.Int64
	navigates atomic.Int64
	closed    atomic.Bool
}

func (d *fakeDriver) Snapshot(ctx context.Context, taskID, sessionID string) (*contract.PageSnapshot, error) {
	d.snaps.Add(1)
	return BuildSnapshot(RawPage{URL: d.url}, taskID, sessionID), nil
}
func (d *fakeDriver) Act(ctx context.Context, a contract.Action, taskID, sessionID string) (*contract.PageSnapshot, error) {
	d.acts.Add(1)
	return d.Snapshot(ctx, taskID, sessionID)
}
func (d *fakeDriver) EnsureSnapshot(ctx context.Context, taskID, sessionID string) error {
	_, err := d.Snapshot(ctx, taskID, sessionID)
	return err
}
func (d *fakeDriver) Navigate(ctx context.Context, url string) error {
	u, err := NormalizeURL(url)
	if err != nil {
		return err
	}
	d.url = u
	d.navigates.Add(1)
	return nil
}
func (d *fakeDriver) Close() error { d.closed.Store(true); return nil }

func newFakePool(size int, affinity bool) (*Pool, *atomic.Int64) {
	var created atomic.Int64
	factory := func() (Driver, error) {
		return &fakeDriver{id: int(created.Add(1))}, nil
	}
	p := NewPoolWithFactory(size, factory, nil)
	p.ClusterAffinity = affinity
	return p, &created
}

func TestSessionAffinityAndRebind(t *testing.T) {
	p, _ := newFakePool(2, false)
	defer p.Close()
	ctx := context.Background()

	// First bind pins one tab; subsequent calls reuse it.
	rebound, err := p.BindSession(ctx, "s1", "https://a.test")
	if err != nil || rebound {
		t.Fatalf("first bind should not rebound: rebound=%v err=%v", rebound, err)
	}
	if !p.SessionBound("s1") {
		t.Fatal("session must be bound")
	}
	d1, _ := p.bound("s1")
	for i := 0; i < 3; i++ {
		if _, err := p.Snapshot(ctx, "t1", "s1"); err != nil {
			t.Fatal(err)
		}
	}
	if d1.(*fakeDriver).snaps.Load() != 3 {
		t.Fatalf("expected 3 snapshots on the same driver, got %d", d1.(*fakeDriver).snaps.Load())
	}

	// Same URL reuses the tab without rebind.
	rebound, err = p.BindSession(ctx, "s1", "https://a.test")
	if err != nil || rebound {
		t.Fatalf("same-url bind should reuse: rebound=%v err=%v", rebound, err)
	}
	if d1.(*fakeDriver).closed.Load() {
		t.Fatal("same-url bind must not close the tab")
	}

	// Different URL closes the stale tab and opens a fresh one with a rebind event.
	rebound, err = p.BindSession(ctx, "s1", "https://b.test")
	if err != nil || !rebound {
		t.Fatalf("url change must rebound: rebound=%v err=%v", rebound, err)
	}
	if !d1.(*fakeDriver).closed.Load() {
		t.Fatal("old tab must be closed on rebind")
	}
	d2, _ := p.bound("s1")
	if d2 == d1 || d2.(*fakeDriver).url != "https://b.test" {
		t.Fatalf("expected fresh tab at b.test, got %+v", d2)
	}
	if st := p.Stats(); st["rebinds"].(int64) != 1 {
		t.Fatalf("unexpected stats: %+v", st)
	}
}

func TestClusterAffinityRebindAndRelease(t *testing.T) {
	p, _ := newFakePool(2, true)
	defer p.Close()
	ctx := context.Background()

	// A new owner replica has no local tab: first bind must trigger SESSION_REBOUND.
	rebound, err := p.BindSession(ctx, "s9", "https://c.test")
	if err != nil || !rebound {
		t.Fatalf("new owner must report affinity rebound: rebound=%v err=%v", rebound, err)
	}
	if _, err := p.Act(ctx, contract.Action{Type: contract.ActionObserve}, "t9", "s9"); err != nil {
		t.Fatal(err)
	}
	d, _ := p.bound("s9")
	if d.(*fakeDriver).acts.Load() != 1 {
		t.Fatalf("expected act on pinned driver, got %d", d.(*fakeDriver).acts.Load())
	}

	p.ReleaseSession("s9")
	if p.SessionBound("s9") || !d.(*fakeDriver).closed.Load() {
		t.Fatal("release must remove and close the session tab")
	}
	if swept := p.SweepSessions(time.Nanosecond); swept != 0 {
		t.Fatalf("unexpected sweep count: %d", swept)
	}
}

func TestBindSessionRejectsUnsafeURL(t *testing.T) {
	p, _ := newFakePool(1, false)
	defer p.Close()
	if _, err := p.BindSession(context.Background(), "s1", "javascript:alert(1)"); err == nil {
		t.Fatal("unsafe URL must be rejected")
	}
	if p.SessionBound("s1") {
		t.Fatal("failed bind must not create a session")
	}
}

func TestPoolFactoryFailureIsNotLeaked(t *testing.T) {
	p := NewPoolWithFactory(1, func() (Driver, error) { return nil, errors.New("browser gone") }, nil)
	defer p.Close()
	if _, err := p.BindSession(context.Background(), "s1", "https://a.test"); err == nil {
		t.Fatal("expected factory failure")
	}
	if p.SessionBound("s1") {
		t.Fatal("failed bind must not create a session")
	}
}

func TestBindSessionWithoutStartURL(t *testing.T) {
	p, created := newFakePool(1, false)
	defer p.Close()
	ctx := context.Background()

	// No start_url is valid: the task may navigate later via act(goto).
	rebound, err := p.BindSession(ctx, "blank", "   ")
	if err != nil || rebound {
		t.Fatalf("blank start url must bind a fresh tab: rebound=%v err=%v", rebound, err)
	}
	d, ok := p.bound("blank")
	if !ok || created.Load() != 1 {
		t.Fatalf("expected one fresh blank driver, bound=%v created=%d", ok, created.Load())
	}
	if d.(*fakeDriver).navigates.Load() != 0 {
		t.Fatal("blank bind must not navigate")
	}
	rebound, err = p.BindSession(ctx, "blank", "")
	if err != nil || rebound {
		t.Fatalf("re-binding blank session must reuse tab: rebound=%v err=%v", rebound, err)
	}
	if created.Load() != 1 {
		t.Fatalf("blank rebind must not allocate another tab, got %d", created.Load())
	}
	// Transitioning from blank to a real URL rebuilds and navigates.
	rebound, err = p.BindSession(ctx, "blank", "https://a.test")
	if err != nil || !rebound {
		t.Fatalf("blank -> url transition must rebind: rebound=%v err=%v", rebound, err)
	}
	if !d.(*fakeDriver).closed.Load() {
		t.Fatal("previous blank tab must be closed")
	}
}
