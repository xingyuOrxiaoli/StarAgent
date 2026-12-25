package ratelimit

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestConcurrencyFastReject(t *testing.T) {
	l := New(600, 60000, 1)
	release, err := l.AcquireTask(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.AcquireTask(context.Background()); err == nil {
		t.Fatal("expected fast rejection when worker pool full")
	}
	release()
	r2, err := l.AcquireTask(context.Background())
	if err != nil {
		t.Fatalf("slot should be reusable after release: %v", err)
	}
	r2()
}

func TestAllowModelCall(t *testing.T) {
	l := New(6000, 600000, 2)
	if err := l.AllowModelCall(context.Background(), 100); err != nil {
		t.Fatal(err)
	}
}

func TestPreAdmitFastRejectByConcurrency(t *testing.T) {
	l := New(600, 600000, 1)
	release, err := l.PreAdmit(context.Background(), "t1", 1000)
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	start := time.Now()
	_, err = l.PreAdmit(context.Background(), "t2", 1000)
	elapsed := time.Since(start)
	var rle *RateLimitError
	if !errors.As(err, &rle) || rle.Dimension != "concurrency" || !errors.Is(err, ErrRateLimited) {
		t.Fatalf("expected concurrency RateLimitError, got %v", err)
	}
	if elapsed > 50*time.Millisecond {
		t.Fatalf("admission blocked for %v, expected fast fail", elapsed)
	}
	if rle.RetryAfter <= 0 || l.InFlight() != 1 {
		t.Fatalf("missing retry hint or leaked slot: retry=%v in_flight=%d", rle.RetryAfter, l.InFlight())
	}
}

func TestAllowModelCallFastRejectByRPM(t *testing.T) {
	// rpm=60 -> 1 token/sec, burst=2
	l := New(60, 600000, 4)
	if err := l.AllowModelCall(context.Background(), 0); err != nil {
		t.Fatal(err)
	}
	if err := l.AllowModelCall(context.Background(), 0); err != nil {
		t.Fatal(err)
	}
	err := l.AllowModelCall(context.Background(), 0)
	var rle *RateLimitError
	if !errors.As(err, &rle) || rle.Dimension != "rpm" {
		t.Fatalf("expected rpm RateLimitError, got %v", err)
	}
	if rle.RetryAfter < 100*time.Millisecond {
		t.Fatalf("unexpected retry hint: %v", rle.RetryAfter)
	}
}

func TestPreAdmitRollsBackSlotOnTPMReject(t *testing.T) {
	// tpm=6000 -> burst=200 tokens, smaller than the 1000-token estimate.
	l := New(600, 6000, 2)
	_, err := l.PreAdmit(context.Background(), "t-tpm", 1000)
	var rle *RateLimitError
	if !errors.As(err, &rle) || rle.Dimension != "tpm" {
		t.Fatalf("expected tpm RateLimitError, got %v", err)
	}
	if l.InFlight() != 0 {
		t.Fatalf("rejected admission leaked a concurrency slot: in_flight=%d", l.InFlight())
	}
}
