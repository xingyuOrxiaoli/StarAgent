package server

import (
	"net/http"
	"sync/atomic"
	"time"

	"github.com/xingyuOrxiaoli/StarAgent/internal/budget"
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
		if s.Cluster != nil {
			storage = "postgresql"
		}
	}
	executorStats := map[string]any{}
	if p, ok := s.Exec.(interface{ Stats() map[string]any }); ok {
		executorStats = p.Stats()
	}

	ledger := budget.Stats{TTLSec: int(budget.DefaultTaskTTL / time.Second), MaxTasks: budget.DefaultMaxTasks}
	if s.Ledger != nil {
		ledger = s.Ledger.Stats()
	}
	profiling := map[string]any{"enabled": false, "addr": ""}
	if s.Cfg != nil {
		profiling = map[string]any{"enabled": s.Cfg.Pprof.Enabled, "addr": s.Cfg.Pprof.Addr}
	}
	clusterInfo := map[string]any{"mode": "single", "replica_id": ""}
	if s.Cluster != nil {
		clusterInfo = map[string]any{
			"mode": "cluster", "replica_id": s.Cluster.ReplicaID,
			"lease_ttl_sec": int(s.Cluster.LeaseTTL / time.Second),
		}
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
		"cluster":  clusterInfo,
		"executor": executorStats,
		"ledger": map[string]any{
			"tasks":           ledger.Tasks,
			"settled":         ledger.Settled,
			"reclaimed":       ledger.Reclaimed,
			"stale_reclaimed": ledger.StaleReclaimed,
			"ttl_sec":         ledger.TTLSec,
			"max_tasks":       ledger.MaxTasks,
		},
		"profiling": profiling,
		"dependencies": map[string]any{
			"storage":        storage,
			"external_cache": "none",
		},
	})
}
