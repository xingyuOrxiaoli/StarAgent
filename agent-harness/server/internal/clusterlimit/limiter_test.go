package clusterlimit

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/xingyuOrxiaoli/StarAgent/internal/ratelimit"
)

func newMiniLimiter(t *testing.T, rpm float64, tpm, maxConcurrent int, leaseTTL time.Duration) (*Limiter, *miniredis.Miniredis) {
	t.Helper()
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	return New(client, rpm, tpm, maxConcurrent, leaseTTL, "test"), mr
}

func assertDim(t *testing.T, err error, want string) {
	t.Helper()
	var rle *ratelimit.RateLimitError
	if !errors.As(err, &rle) || rle.Dimension != want || rle.RetryAfter <= 0 {
		t.Fatalf("expected RateLimitError(%s), got %v", want, err)
	}
}

func TestClusterAdmissionConcurrencyAndRelease(t *testing.T) {
	l, _ := newMiniLimiter(t, 1000, 1000000, 1, 30*time.Second)
	ctx := context.Background()
	release, err := l.PreAdmit(ctx, "t1", 1000)
	if err != nil {
		t.Fatal(err)
	}
	_, err = l.PreAdmit(ctx, "t2", 1000)
	assertDim(t, err, "concurrency")
	if ok, err := l.RenewLease(ctx, "t1"); err != nil || !ok {
		t.Fatalf("t1 should renew its lease: ok=%v err=%v", ok, err)
	}
	if ok, err := l.RenewLease(ctx, "t2"); err != nil || ok {
		t.Fatalf("t2 must not renew a lease it never held: ok=%v err=%v", ok, err)
	}
	release()
	if l.InFlight() != 0 {
		t.Fatalf("expected 0 in-flight after release, got %d", l.InFlight())
	}
	release2, err := l.PreAdmit(ctx, "t2", 1000)
	if err != nil {
		t.Fatalf("t2 should be admitted after release: %v", err)
	}
	release2()
}

func TestClusterAdmissionRPMAndTPM(t *testing.T) {
	l, _ := newMiniLimiter(t, 2, 250, 10, 30*time.Second)
	ctx := context.Background()
	r1, err := l.PreAdmit(ctx, "t1", 100)
	if err != nil {
		t.Fatal(err)
	}
	r2, err := l.PreAdmit(ctx, "t2", 100)
	if err != nil {
		t.Fatal(err)
	}
	_, err = l.PreAdmit(ctx, "t3", 100)
	assertDim(t, err, "rpm")
	r1()
	r2()

	l2, _ := newMiniLimiter(t, 1000, 250, 10, 30*time.Second)
	a1, err := l2.PreAdmit(ctx, "a1", 100)
	if err != nil {
		t.Fatal(err)
	}
	a2, err := l2.PreAdmit(ctx, "a2", 100)
	if err != nil {
		t.Fatal(err)
	}
	_, err = l2.PreAdmit(ctx, "a3", 100)
	assertDim(t, err, "tpm")
	a1()
	a2()
	if err := l2.AllowModelCall(ctx, 50); err != nil {
		t.Fatalf("remaining 50 tokens should be allowed: %v", err)
	}
	assertDim(t, l2.AllowModelCall(ctx, 100), "tpm")
}

func TestClusterLeaseExpiryReclaimsSlot(t *testing.T) {
	l, _ := newMiniLimiter(t, 1000, 1000000, 1, 200*time.Millisecond)
	ctx := context.Background()
	if _, err := l.PreAdmit(ctx, "crashed", 1000); err != nil {
		t.Fatal(err)
	}
	assertDim(t, func() error {
		_, err := l.PreAdmit(ctx, "next", 1000)
		return err
	}(), "concurrency")
	l.now = func() time.Time { return time.Now().Add(250 * time.Millisecond) }
	if l.InFlight() != 0 {
		t.Fatalf("expired lease must be reclaimed, got %d", l.InFlight())
	}
	release, err := l.PreAdmit(ctx, "next", 1000)
	if err != nil {
		t.Fatalf("expected admission after lease expiry: %v", err)
	}
	release()
}
