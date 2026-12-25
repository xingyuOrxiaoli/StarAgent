package ratelimit

import "context"

// Admission is the three-dimensional admission contract shared by the local
// in-process limiter and the Redis-backed cluster limiter.
type Admission interface {
	PreAdmit(ctx context.Context, taskID string, estimatedTokens int) (func(), error)
	AllowModelCall(ctx context.Context, estimatedTokens int) error
	Limits() (float64, int, int)
	InFlight() int
}

var _ Admission = (*Limiter)(nil)
