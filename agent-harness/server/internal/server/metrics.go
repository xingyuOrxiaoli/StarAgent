package server

import (
	"net/http"
	"sync/atomic"
)

// runtimeStats holds lock-free counters for the local runtime.
// No Redis or external metrics backend is involved.
type runtimeStats struct {
	submitted    atomic.Int64
	succeeded    atomic.Int64
	failed       atomic.Int64
	cancelled    atomic.Int64
	rate_limited atomic.Int64
}

// metrics exposes a self-contained runtime snapshot for local diagnostics
// and load-test reports. All values come from in-memory state.
func (s *Server) metrics(w http.ResponseWriter, r *http.Request) {
	s.sweepTasks()

	s.mu.Lock()
	var running, buffered, subscribers int64
	for _, rt := range s.tasks {
		rt.mu.Lock()
		if !rt.done {
			running++
		} else {
			buffered++
		}
		subscribers += int64(rt.subscribers)
		rt.mu.Unlock()
	}
	s.mu.Unlock()

	remoteTokens, remoteCapTokens, remoteCost, remoteCapCost, exhausted := 0, 0, 0.0, 0.0, false
	if s.Ledger != nil {
		remoteTokens, remoteCapTokens, remoteCost, remoteCapCost, exhausted = s.Ledger.GlobalUsage()
	}

	rpm := 0.0
	tpm, maxConcurrent := 0, 0
	inFlight := 0
	if s.Limiter != nil {
		rpm, tpm, maxConcurrent = s.Limiter.Limits()
		inFlight = s.Limiter.InFlight()
	}

	storage := "memory"
	if s.Store != nil {
		storage = "sqlite"
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"service": "AgentHarness",
		"status":  "ok",
		"tasks": map[string]any{
			"running":      running,
			"buffered_sse": buffered,
			"subscribers":  subscribers,
			"submitted":    s.stats.submitted.Load(),
			"succeeded":    s.stats.succeeded.Load(),
			"failed":       s.stats.failed.Load(),
			"cancelled":    s.stats.cancelled.Load(),
			"rate_limited": s.stats.rate_limited.Load(),
		},
		"limits": map[string]any{
			"rpm":            rpm,
			"tpm":            tpm,
			"max_concurrent": maxConcurrent,
			"in_flight":      inFlight,
		},
		"remote_budget": map[string]any{
			"used_tokens":   remoteTokens,
			"cap_tokens":    remoteCapTokens,
			"used_cost_cny": remoteCost,
			"cap_cost_cny":  remoteCapCost,
			"exhausted":     exhausted,
		},
		"dependencies": map[string]any{
			"storage":        storage,
			"external_cache": "none",
		},
	})
}
