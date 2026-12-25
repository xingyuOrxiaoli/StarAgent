// Package ratelimit enforces the three-dimensional ceiling:
// requests per minute (RPM), tokens per minute (TPM), and concurrent tasks.
// All checks are non-blocking fail-fast so the HTTP layer can return 429 immediately.
package ratelimit

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"golang.org/x/time/rate"
)

// ErrRateLimited is the sentinel for any dimension of fast-fail throttling.
var ErrRateLimited = errors.New("rate limited")

// RateLimitError carries the throttled dimension and a suggested retry delay.
type RateLimitError struct {
	Dimension  string // concurrency | rpm | tpm
	RetryAfter time.Duration
	Message    string
}

func (e *RateLimitError) Error() string {
	return fmt.Sprintf("rate limited by %s: %s", e.Dimension, e.Message)
}

func (e *RateLimitError) Unwrap() error { return ErrRateLimited }

// Limiter combines local token buckets with a bounded concurrency semaphore.
// This is intentionally self-contained: no Redis or external cache is required
// for the single-host local runtime; SQLite + in-memory state are sufficient.
type Limiter struct {
	rpm  *rate.Limiter
	tpm  *rate.Limiter
	sema chan struct{}
	mu   sync.Mutex
}

// New constructs a limiter from requests/minute, tokens/minute and max concurrency.
func New(rpm float64, tpm int, maxConcurrent int) *Limiter {
	if rpm <= 0 {
		rpm = 30
	}
	if tpm <= 0 {
		tpm = 60000
	}
	if maxConcurrent <= 0 {
		maxConcurrent = 4
	}
	return &Limiter{
		rpm:  rate.NewLimiter(rate.Limit(rpm/60.0), int(rpm/60.0)+1),
		tpm:  rate.NewLimiter(rate.Limit(float64(tpm)/60.0), tpm/60+100),
		sema: make(chan struct{}, maxConcurrent),
	}
}

// PreAdmit performs one non-blocking admission pass across all three ceilings.
// On success it returns the concurrency-slot release func; on failure no slot is leaked.
func (l *Limiter) PreAdmit(ctx context.Context, taskID string, estimatedTokens int) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	release, err := l.AcquireTask(ctx)
	if err != nil {
		return nil, err
	}
	if err := l.AllowModelCall(ctx, estimatedTokens); err != nil {
		release()
		return nil, err
	}
	return release, nil
}

// AcquireTask reserves a concurrency slot without blocking; caller must call Release when done.
func (l *Limiter) AcquireTask(ctx context.Context) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	select {
	case l.sema <- struct{}{}:
		return func() { <-l.sema }, nil
	default:
		return nil, &RateLimitError{
			Dimension:  "concurrency",
			RetryAfter: 200 * time.Millisecond,
			Message:    "worker pool full",
		}
	}
}

// AllowModelCall checks RPM and estimated token cost without blocking.
func (l *Limiter) AllowModelCall(ctx context.Context, estimatedTokens int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	now := time.Now()
	if !l.rpm.AllowN(now, 1) {
		return &RateLimitError{
			Dimension:  "rpm",
			RetryAfter: retryDelay(float64(l.rpm.Limit())),
			Message:    "requests per minute exhausted",
		}
	}
	if n := estimatedTokens; n > 0 && !l.tpm.AllowN(now, n) {
		return &RateLimitError{
			Dimension:  "tpm",
			RetryAfter: retryDelay(float64(l.tpm.Limit()) / float64(n)),
			Message:    "tokens per minute exhausted",
		}
	}
	return nil
}

// retryDelay converts a tokens-per-second refill rate to a bounded retry hint.
func retryDelay(perSec float64) time.Duration {
	if perSec <= 0 {
		return time.Second
	}
	d := time.Duration(float64(time.Second) / perSec)
	if d < 100*time.Millisecond {
		d = 100 * time.Millisecond
	}
	if d > 30*time.Second {
		d = 30 * time.Second
	}
	return d
}

// InFlight returns current concurrent task count.
func (l *Limiter) InFlight() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.sema)
}

// Limits returns the configured RPM/TPM/concurrency ceilings for diagnostics.
func (l *Limiter) Limits() (float64, int, int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return float64(l.rpm.Limit()) * 60, int(l.tpm.Limit() * 60), cap(l.sema)
}
