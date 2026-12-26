package budget

import "github.com/xingyuOrxiaoli/StarAgent/internal/contract"

// LedgerStore is the budget-accounting contract shared by the in-memory ledger
// and the PostgreSQL-backed cluster ledger. RemoteExhausted also satisfies
// model.BudgetSignal for Router backoff.
type LedgerStore interface {
	Reserve(taskID string, spec contract.BudgetSpec) error
	Charge(taskID string, stepSeq, tokensIn, tokensOut int, costCNY float64, remote bool) (ChargeResult, error)
	Snapshot(taskID string) (ChargeResult, contract.BudgetSpec, bool)
	Settle(taskID string) (ChargeResult, bool)
	RemoteExhausted() bool
	GlobalUsage() (usedTokens, capTokens int, usedCost, capCost float64, exhausted bool)
	Stats() Stats
	Close()
}

var _ LedgerStore = (*Ledger)(nil)
