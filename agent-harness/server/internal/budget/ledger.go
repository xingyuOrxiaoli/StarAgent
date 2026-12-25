// Package budget implements token/cost pre-deduction, step settlement and hard ceilings.
// Charge is idempotent by (taskID, stepSeq) so retries never double-charge.
// Settled task accounts are reclaimed after TTL to bound in-memory ledger growth;
// global remote-channel counters stay cumulative so the ceiling cannot be bypassed.
package budget

import (
	"sort"
	"sync"
	"time"

	"github.com/xingyuOrxiaoli/StarAgent/internal/contract"
)

const (
	// DefaultTaskTTL bounds how long a settled task account stays in memory.
	DefaultTaskTTL = 10 * time.Minute
	// DefaultMaxTasks bounds settled accounts that have not yet reached TTL.
	DefaultMaxTasks = 4096
	// DefaultSweepInterval is the background janitor cadence.
	DefaultSweepInterval = time.Minute
	// staleGracePeriod is added to the task wall-clock ceiling before an
	// unsettled (e.g. abandoned or crashed) account is reclaimed.
	staleGracePeriod = time.Minute
)

// Ledger tracks per-task budgets and global remote-channel usage.
type Ledger struct {
	mu sync.Mutex

	tasks map[string]*account

	// TaskTTL / MaxTasks bound in-memory retention of task accounts.
	TaskTTL        time.Duration
	MaxTasks       int
	reclaimed      int64
	staleReclaimed int64
	janitorOnce    sync.Once
	stopOnce       sync.Once
	janitorStop    chan struct{}

	// Global remote ceilings for Router backoff (Rule 3).
	RemoteTokenCap int
	RemoteTokenUse int
	RemoteCostCap  float64
	RemoteCostUse  float64
}

type account struct {
	Spec        contract.BudgetSpec
	Reserved    int
	TokensUsed  int
	CostCNY     float64
	WallClockMS int64
	StartedAt   time.Time
	UpdatedAt   time.Time
	SettledAt   time.Time    // zero while the task is active
	Charged     map[int]bool // step_seq idempotency
}

// Stats is a diagnostic snapshot of ledger retention and reclamation.
type Stats struct {
	Tasks          int   `json:"tasks"`
	Settled        int   `json:"settled"`
	Reclaimed      int64 `json:"reclaimed"`
	StaleReclaimed int64 `json:"stale_reclaimed"`
	TTLSec         int   `json:"ttl_sec"`
	MaxTasks       int   `json:"max_tasks"`
}

// NewLedger creates an empty ledger with default retention and global remote limits.
func NewLedger(remoteTokenCap int, remoteCostCap float64) *Ledger {
	return NewLedgerWithPolicy(DefaultTaskTTL, DefaultMaxTasks, remoteTokenCap, remoteCostCap)
}

// NewLedgerWithPolicy creates a ledger with explicit task-account TTL and capacity.
// A non-positive ttl or maxTasks falls back to the defaults.
func NewLedgerWithPolicy(ttl time.Duration, maxTasks, remoteTokenCap int, remoteCostCap float64) *Ledger {
	if ttl <= 0 {
		ttl = DefaultTaskTTL
	}
	if maxTasks <= 0 {
		maxTasks = DefaultMaxTasks
	}
	return &Ledger{
		tasks:          map[string]*account{},
		TaskTTL:        ttl,
		MaxTasks:       maxTasks,
		RemoteTokenCap: remoteTokenCap,
		RemoteCostCap:  remoteCostCap,
	}
}

// StartJanitor runs a background TTL sweep at the given interval. It is idempotent;
// call Close to stop the goroutine on shutdown.
func (l *Ledger) StartJanitor(interval time.Duration) {
	if interval <= 0 {
		interval = DefaultSweepInterval
	}
	l.janitorOnce.Do(func() {
		stop := make(chan struct{})
		l.mu.Lock()
		l.janitorStop = stop
		l.mu.Unlock()
		go func() {
			ticker := time.NewTicker(interval)
			defer ticker.Stop()
			for {
				select {
				case <-stop:
					return
				case <-ticker.C:
					l.Sweep()
				}
			}
		}()
	})
}

// Close stops the background janitor. It is safe to call more than once.
func (l *Ledger) Close() {
	l.stopOnce.Do(func() {
		l.mu.Lock()
		stop := l.janitorStop
		l.janitorStop = nil
		l.mu.Unlock()
		if stop != nil {
			close(stop)
		}
	})
}

// Sweep reclaims expired task accounts immediately and returns the number removed.
func (l *Ledger) Sweep() int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	before := l.reclaimed
	l.reclaimExpired(time.Now())
	return l.reclaimed - before
}

// Stats returns retention and reclamation counters after an opportunistic sweep.
func (l *Ledger) Stats() Stats {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.reclaimExpired(time.Now())
	settled := 0
	for _, acc := range l.tasks {
		if !acc.SettledAt.IsZero() {
			settled++
		}
	}
	return Stats{
		Tasks:          len(l.tasks),
		Settled:        settled,
		Reclaimed:      l.reclaimed,
		StaleReclaimed: l.staleReclaimed,
		TTLSec:         int(l.TaskTTL / time.Second),
		MaxTasks:       l.MaxTasks,
	}
}

// reclaimExpired removes settled accounts older than TaskTTL, stale unsettled
// accounts past their wall-clock ceiling, and oldest settled accounts when the
// capacity cap is exceeded. Caller must hold l.mu.
func (l *Ledger) reclaimExpired(now time.Time) {
	for id, acc := range l.tasks {
		var expired, stale bool
		if !acc.SettledAt.IsZero() {
			expired = now.Sub(acc.SettledAt) >= l.TaskTTL
		} else {
			hardLimit := l.TaskTTL + time.Duration(acc.Spec.MaxWallClockSec)*time.Second + staleGracePeriod
			if now.Sub(acc.UpdatedAt) >= hardLimit {
				expired, stale = true, true
			}
		}
		if expired {
			delete(l.tasks, id)
			l.reclaimed++
			if stale {
				l.staleReclaimed++
			}
		}
	}

	// Active accounts are protected by the concurrency limiter; only settled
	// accounts are evicted by capacity so a running task never loses its ledger.
	if l.MaxTasks > 0 && len(l.tasks) > l.MaxTasks {
		type item struct {
			id string
			at time.Time
		}
		settled := make([]item, 0, len(l.tasks))
		for id, acc := range l.tasks {
			if !acc.SettledAt.IsZero() {
				settled = append(settled, item{id: id, at: acc.SettledAt})
			}
		}
		sort.Slice(settled, func(i, j int) bool { return settled[i].at.Before(settled[j].at) })
		excess := len(l.tasks) - l.MaxTasks
		if excess > len(settled) {
			excess = len(settled)
		}
		for _, it := range settled[:excess] {
			delete(l.tasks, it.id)
			l.reclaimed++
		}
	}
}

// Reserve pre-deducts an estimated token budget before a task starts.
func (l *Ledger) Reserve(taskID string, spec contract.BudgetSpec) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.reclaimExpired(time.Now())
	if _, exists := l.tasks[taskID]; exists {
		return nil // idempotent for duplicate task start
	}
	est := spec.MaxTokens / 4
	if est < 500 {
		est = 500
	}
	now := time.Now()
	l.tasks[taskID] = &account{
		Spec:      spec,
		Reserved:  est,
		StartedAt: now,
		UpdatedAt: now,
		Charged:   map[int]bool{},
	}
	return nil
}

// ChargeResult reports the remaining headroom after a step.
type ChargeResult struct {
	TokensUsed  int
	CostCNY     float64
	Steps       int
	Exceeded    bool
	Reason      string
	WallClockMS int64
}

// Charge atomically records one step's usage; duplicate stepSeq is a no-op.
func (l *Ledger) Charge(taskID string, stepSeq int, tokensIn, tokensOut int, costCNY float64, remote bool) (ChargeResult, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	acc, ok := l.tasks[taskID]
	if !ok {
		return ChargeResult{}, &contract.ToolError{Class: contract.ErrNonRetryable, Code: "BUDGET_UNKNOWN_TASK", Message: taskID}
	}
	if acc.Charged[stepSeq] {
		return ChargeResult{TokensUsed: acc.TokensUsed, CostCNY: acc.CostCNY, Steps: len(acc.Charged)}, nil
	}
	acc.Charged[stepSeq] = true
	acc.TokensUsed += tokensIn + tokensOut
	acc.CostCNY += costCNY
	acc.UpdatedAt = time.Now()
	acc.WallClockMS = time.Since(acc.StartedAt).Milliseconds()

	if remote {
		l.RemoteTokenUse += tokensIn + tokensOut
		l.RemoteCostUse += costCNY
	}

	res := ChargeResult{
		TokensUsed:  acc.TokensUsed,
		CostCNY:     acc.CostCNY,
		Steps:       len(acc.Charged),
		WallClockMS: acc.WallClockMS,
	}
	switch {
	case len(acc.Charged) > acc.Spec.MaxSteps:
		res.Exceeded, res.Reason = true, "MAX_STEPS"
	case acc.TokensUsed > acc.Spec.MaxTokens:
		res.Exceeded, res.Reason = true, "MAX_TOKENS"
	case acc.CostCNY > acc.Spec.MaxCostCNY:
		res.Exceeded, res.Reason = true, "MAX_COST"
	case acc.WallClockMS > int64(acc.Spec.MaxWallClockSec)*1000:
		res.Exceeded, res.Reason = true, "MAX_WALL_CLOCK"
	}
	return res, nil
}

// Snapshot returns the current accounting and ceiling for one task without mutating state.
func (l *Ledger) Snapshot(taskID string) (ChargeResult, contract.BudgetSpec, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.reclaimExpired(time.Now())
	acc, ok := l.tasks[taskID]
	if !ok {
		return ChargeResult{}, contract.BudgetSpec{}, false
	}
	return ChargeResult{
		TokensUsed:  acc.TokensUsed,
		CostCNY:     acc.CostCNY,
		Steps:       len(acc.Charged),
		WallClockMS: time.Since(acc.StartedAt).Milliseconds(),
	}, acc.Spec, true
}

// Settle releases the unused pre-deduction and returns the final accounting.
// Repeated Settle calls do not extend the account's TTL.
func (l *Ledger) Settle(taskID string) (ChargeResult, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	acc, ok := l.tasks[taskID]
	if !ok {
		return ChargeResult{}, false
	}
	unused := acc.Reserved - acc.TokensUsed
	if unused > 0 {
		acc.Reserved -= unused
	}
	now := time.Now()
	acc.UpdatedAt = now
	if acc.SettledAt.IsZero() {
		acc.SettledAt = now
	}
	return ChargeResult{
		TokensUsed:  acc.TokensUsed,
		CostCNY:     acc.CostCNY,
		Steps:       len(acc.Charged),
		WallClockMS: acc.WallClockMS,
	}, true
}

// RemoteExhausted implements model.BudgetSignal.
func (l *Ledger) RemoteExhausted() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return (l.RemoteTokenCap > 0 && l.RemoteTokenUse >= l.RemoteTokenCap) ||
		(l.RemoteCostCap > 0 && l.RemoteCostUse >= l.RemoteCostCap)
}

// GlobalUsage returns the global remote-channel budget state for diagnostics.
func (l *Ledger) GlobalUsage() (usedTokens, capTokens int, usedCost, capCost float64, exhausted bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.RemoteTokenUse, l.RemoteTokenCap, l.RemoteCostUse, l.RemoteCostCap,
		(l.RemoteTokenCap > 0 && l.RemoteTokenUse >= l.RemoteTokenCap) ||
			(l.RemoteCostCap > 0 && l.RemoteCostUse >= l.RemoteCostCap)
}
