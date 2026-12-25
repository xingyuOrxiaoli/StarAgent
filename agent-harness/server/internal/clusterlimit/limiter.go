// Package clusterlimit implements ratelimit.Admission on Redis using atomic Lua
// scripts so RPM, TPM and concurrency ceilings hold across all replicas.
package clusterlimit

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/xingyuOrxiaoli/StarAgent/internal/ratelimit"
)

const admitScript = `
local rpm_key = KEYS[1]
local tpm_key = KEYS[2]
local inflight = KEYS[3]
local task_id = ARGV[1]
local est = tonumber(ARGV[2])
local rpm = tonumber(ARGV[3])
local tpm = tonumber(ARGV[4])
local max_c = tonumber(ARGV[5])
local now_ms = tonumber(ARGV[6])
local lease_ms = tonumber(ARGV[7])
local window_ms = tonumber(ARGV[8])

redis.call('ZREMRANGEBYSCORE', inflight, '-inf', now_ms)
if redis.call('ZCARD', inflight) >= max_c then
  return {0, 'concurrency', 200}
end
local rn = redis.call('INCR', rpm_key)
if rn == 1 then redis.call('PEXPIRE', rpm_key, window_ms) end
if rn > rpm then
  redis.call('DECR', rpm_key)
  return {0, 'rpm', math.ceil(window_ms / math.max(rpm, 1))}
end
local tn = redis.call('INCRBY', tpm_key, est)
if tn == est then redis.call('PEXPIRE', tpm_key, window_ms) end
if tn > tpm then
  redis.call('INCRBY', tpm_key, -est)
  return {0, 'tpm', math.ceil(window_ms / math.max(1, math.floor(tpm / math.max(est, 1))))}
end
redis.call('ZADD', inflight, now_ms + lease_ms, task_id)
return {1, '', 0}
`

const allowScript = `
local rpm_key = KEYS[1]
local tpm_key = KEYS[2]
local est = tonumber(ARGV[1])
local rpm = tonumber(ARGV[2])
local tpm = tonumber(ARGV[3])
local window_ms = tonumber(ARGV[4])
local rn = redis.call('INCR', rpm_key)
if rn == 1 then redis.call('PEXPIRE', rpm_key, window_ms) end
if rn > rpm then
  redis.call('DECR', rpm_key)
  return {0, 'rpm', math.ceil(window_ms / math.max(rpm, 1))}
end
if est > 0 then
  local tn = redis.call('INCRBY', tpm_key, est)
  if tn == est then redis.call('PEXPIRE', tpm_key, window_ms) end
  if tn > tpm then
    redis.call('INCRBY', tpm_key, -est)
    return {0, 'tpm', math.ceil(window_ms / math.max(1, math.floor(tpm / math.max(est, 1))))}
  end
end
return {1, '', 0}
`

const releaseScript = `return redis.call('ZREM', KEYS[1], ARGV[1])`

const renewScript = `
local score = tonumber(redis.call('ZSCORE', KEYS[1], ARGV[1]))
if score and score > tonumber(ARGV[3]) then
  redis.call('ZADD', KEYS[1], tonumber(ARGV[2]), ARGV[1])
  return 1
end
return 0
`

// Limiter is the Redis-backed three-dimensional admission controller.
type Limiter struct {
	client        *redis.Client
	rpm           float64
	tpm           int
	maxConcurrent int
	leaseTTL      time.Duration
	window        time.Duration
	prefix        string
	now           func() time.Time
}

// New constructs a cluster limiter. Prefix isolates environments on one Redis.
func New(client *redis.Client, rpm float64, tpm, maxConcurrent int, leaseTTL time.Duration, prefix string) *Limiter {
	if rpm <= 0 {
		rpm = 30
	}
	if tpm <= 0 {
		tpm = 60000
	}
	if maxConcurrent <= 0 {
		maxConcurrent = 4
	}
	if leaseTTL <= 0 {
		leaseTTL = 30 * time.Second
	}
	if prefix == "" {
		prefix = "harness"
	}
	return &Limiter{
		client:        client,
		rpm:           rpm,
		tpm:           tpm,
		maxConcurrent: maxConcurrent,
		leaseTTL:      leaseTTL,
		window:        time.Minute,
		prefix:        prefix,
		now:           time.Now,
	}
}

func (l *Limiter) keys() []string {
	return []string{l.prefix + ":rpm", l.prefix + ":tpm", l.prefix + ":inflight"}
}

// PreAdmit checks all three ceilings atomically and returns a release function.
// On rejection no slot or quota is consumed, preserving the 429 fast-fail contract.
func (l *Limiter) PreAdmit(ctx context.Context, taskID string, estimatedTokens int) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	keys := l.keys()
	now := l.now()
	res, err := l.client.Eval(ctx, admitScript, keys,
		taskID, estimatedTokens, l.rpm, l.tpm, l.maxConcurrent,
		now.UnixMilli(), l.leaseTTL.Milliseconds(), l.window.Milliseconds()).Result()
	if err != nil {
		return nil, err
	}
	allowed, dim, retryMS, err := parseResult(res)
	if err != nil {
		return nil, err
	}
	if !allowed {
		return nil, &ratelimit.RateLimitError{
			Dimension:  dim,
			RetryAfter: time.Duration(retryMS) * time.Millisecond,
			Message:    "cluster " + dim + " limit exhausted",
		}
	}
	var released bool
	release := func() {
		if released {
			return
		}
		released = true
		_ = l.client.Eval(context.Background(), releaseScript, []string{keys[2]}, taskID).Err()
	}
	return release, nil
}

// AllowModelCall checks RPM and TPM without holding a concurrency slot.
func (l *Limiter) AllowModelCall(ctx context.Context, estimatedTokens int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	keys := l.keys()
	res, err := l.client.Eval(ctx, allowScript, keys[:2],
		estimatedTokens, l.rpm, l.tpm, l.window.Milliseconds()).Result()
	if err != nil {
		return err
	}
	allowed, dim, retryMS, err := parseResult(res)
	if err != nil {
		return err
	}
	if !allowed {
		return &ratelimit.RateLimitError{
			Dimension:  dim,
			RetryAfter: time.Duration(retryMS) * time.Millisecond,
			Message:    "cluster " + dim + " limit exhausted",
		}
	}
	return nil
}

// RenewLease extends the concurrency-slot lease if taskID still holds one.
func (l *Limiter) RenewLease(ctx context.Context, taskID string) (bool, error) {
	now := l.now()
	res, err := l.client.Eval(ctx, renewScript, []string{l.keys()[2]},
		taskID, now.Add(l.leaseTTL).UnixMilli(), now.UnixMilli()).Int64()
	return res == 1, err
}

// InFlight returns the global number of active concurrency leases.
func (l *Limiter) InFlight() int {
	key := l.keys()[2]
	ctx := context.Background()
	_ = l.client.ZRemRangeByScore(ctx, key, "-inf", strconv.FormatInt(l.now().UnixMilli(), 10)).Err()
	n, err := l.client.ZCard(ctx, key).Result()
	if err != nil {
		return 0
	}
	return int(n)
}

func (l *Limiter) Limits() (float64, int, int) {
	return l.rpm, l.tpm, l.maxConcurrent
}

func (l *Limiter) Close() error { return l.client.Close() }

func parseResult(res any) (bool, string, int64, error) {
	arr, ok := res.([]any)
	if !ok || len(arr) != 3 {
		return false, "", 0, errors.New("unexpected redis admission result")
	}
	allowed, ok := arr[0].(int64)
	if !ok {
		return false, "", 0, errors.New("unexpected redis admission flag")
	}
	dim, _ := arr[1].(string)
	retryMS, ok := arr[2].(int64)
	if !ok {
		return false, "", 0, errors.New("unexpected redis retry hint")
	}
	return allowed == 1, dim, retryMS, nil
}

var _ ratelimit.Admission = (*Limiter)(nil)
