// Package budget implements token/cost pre-deduction, step settlement and hard ceilings.
// Charge is idempotent by (taskID, stepSeq) so retries never double-charge.
package budget

import (
	"sync"
	"time"

	"github.com/xingyuOrxiaoli/StarAgent/internal/contract"
)

// Ledger tracks per-task budgets and global remote-channel usage.
type Ledger struct {
	mu sync.Mutex

	tasks map[string]*account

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
	Charged     map[int]bool // step_seq idempotency
}

// NewLedger creates an empty ledger with global remote limits.
func NewLedger(remoteTokenCap int, remoteCostCap float64) *Ledger {
	return &Ledger{
		tasks:          map[string]*account{},
		RemoteTokenCap: remoteTokenCap,
		RemoteCostCap:  remoteCostCap,
	}
}

// Reserve pre-deducts an estimated token budget before a task starts.
func (l *Ledger) Reserve(taskID string, spec contract.BudgetSpec) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, exists := l.tasks[taskID]; exists {
		return nil // idempotent for duplicate task start
	}
	est := spec.MaxTokens / 4
	if est < 500 {
		est = 500
	}
	l.tasks[taskID] = &account{
		Spec:      spec,
		Reserved:  est,
		StartedAt: time.Now(),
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
