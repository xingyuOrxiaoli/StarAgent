// Package ratelimit enforces the three-dimensional ceiling:
// requests per minute (RPM), tokens per minute (TPM), and concurrent tasks.
package ratelimit

import (
	"context"
	"fmt"
	"sync"

	"golang.org/x/time/rate"
)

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

// AcquireTask reserves a concurrency slot; caller must call Release when done.
func (l *Limiter) AcquireTask(ctx context.Context) (func(), error) {
	select {
	case l.sema <- struct{}{}:
		return func() { <-l.sema }, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("concurrency limit: %w", ctx.Err())
	default:
		return nil, fmt.Errorf("concurrency limit exceeded (worker pool full)")
	}
}

// AllowModelCall checks RPM and estimated token cost before issuing a model request.
func (l *Limiter) AllowModelCall(ctx context.Context, estimatedTokens int) error {
	if err := l.rpm.Wait(ctx); err != nil {
		return fmt.Errorf("RPM limit: %w", err)
	}
	if n := estimatedTokens; n > 0 {
		if err := l.tpm.WaitN(ctx, n); err != nil {
			return fmt.Errorf("TPM limit: %w", err)
		}
	}
	return nil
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
