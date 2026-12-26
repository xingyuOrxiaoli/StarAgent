// Package clusterledger implements budget.LedgerStore on PostgreSQL.
// Step settlement is idempotent by (task_id, step_seq) and the global remote
// budget is a single authoritative row, avoiding cross-replica counter drift.
package clusterledger

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/xingyuOrxiaoli/StarAgent/internal/budget"
	"github.com/xingyuOrxiaoli/StarAgent/internal/contract"
)

// Ledger stores per-task budgets and global remote usage in PostgreSQL.
type Ledger struct {
	db             *sql.DB
	mu             sync.Mutex
	ttl            time.Duration
	reclaimedTotal int64
}

// New initializes the ledger tables and returns a cluster ledger.
func New(db *sql.DB, remoteTokenCap int, remoteCostCap float64) (*Ledger, error) {
	const schema = `
CREATE TABLE IF NOT EXISTS harness_task_budget (
    task_id    TEXT PRIMARY KEY,
    spec_json  TEXT NOT NULL,
    reserved   INTEGER NOT NULL,
    started_at TIMESTAMPTZ NOT NULL,
    settled_at TIMESTAMPTZ
);
CREATE TABLE IF NOT EXISTS harness_ledger_charges (
    task_id    TEXT NOT NULL,
    step_seq   INTEGER NOT NULL,
    tokens_in  INTEGER NOT NULL,
    tokens_out INTEGER NOT NULL,
    cost_cny   DOUBLE PRECISION NOT NULL,
    remote     BOOLEAN NOT NULL,
    charged_at TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (task_id, step_seq)
);
CREATE TABLE IF NOT EXISTS harness_remote_budget (
    id          INTEGER PRIMARY KEY CHECK (id = 1),
    cap_tokens  INTEGER NOT NULL,
    used_tokens INTEGER NOT NULL DEFAULT 0,
    cap_cost    DOUBLE PRECISION NOT NULL,
    used_cost   DOUBLE PRECISION NOT NULL DEFAULT 0
);
INSERT INTO harness_remote_budget(id, cap_tokens, cap_cost) VALUES (1, $1, $2)
ON CONFLICT (id) DO NOTHING;
`
	for _, stmt := range strings.Split(schema, ";") {
		stmt = strings.TrimSpace(stmt)
		if stmt == "" {
			continue
		}
		var args []any
		if strings.HasPrefix(stmt, "INSERT INTO harness_remote_budget") {
			args = []any{remoteTokenCap, remoteCostCap}
		}
		if _, err := db.Exec(stmt, args...); err != nil {
			return nil, err
		}
	}
	return &Ledger{db: db, ttl: budget.DefaultTaskTTL}, nil
}

// SetTTL configures how long settled task budgets remain queryable via /usage.
func (l *Ledger) SetTTL(ttl time.Duration) {
	if ttl > 0 {
		l.mu.Lock()
		l.ttl = ttl
		l.mu.Unlock()
	}
}

func (l *Ledger) Reserve(taskID string, spec contract.BudgetSpec) error {
	raw, err := json.Marshal(spec)
	if err != nil {
		return err
	}
	est := spec.MaxTokens / 4
	if est < 500 {
		est = 500
	}
	_, err = l.db.Exec(
		`INSERT INTO harness_task_budget(task_id, spec_json, reserved, started_at)
		 VALUES($1, $2, $3, NOW()) ON CONFLICT (task_id) DO NOTHING`,
		taskID, string(raw), est)
	return err
}

func (l *Ledger) Charge(taskID string, stepSeq, tokensIn, tokensOut int, costCNY float64, remote bool) (budget.ChargeResult, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return budget.ChargeResult{}, err
	}
	defer tx.Rollback()

	var specJSON string
	var startedAt time.Time
	err = tx.QueryRowContext(ctx,
		`SELECT spec_json, started_at FROM harness_task_budget WHERE task_id=$1`, taskID).Scan(&specJSON, &startedAt)
	if err == sql.ErrNoRows {
		return budget.ChargeResult{}, &contract.ToolError{
			Class: contract.ErrNonRetryable, Code: "BUDGET_UNKNOWN_TASK", Message: taskID,
		}
	}
	if err != nil {
		return budget.ChargeResult{}, err
	}
	var spec contract.BudgetSpec
	if err := json.Unmarshal([]byte(specJSON), &spec); err != nil {
		return budget.ChargeResult{}, err
	}

	res, err := tx.ExecContext(ctx,
		`INSERT INTO harness_ledger_charges(task_id, step_seq, tokens_in, tokens_out, cost_cny, remote, charged_at)
		 VALUES($1, $2, $3, $4, $5, $6, NOW()) ON CONFLICT (task_id, step_seq) DO NOTHING`,
		taskID, stepSeq, tokensIn, tokensOut, costCNY, remote)
	if err != nil {
		return budget.ChargeResult{}, err
	}
	inserted, err := res.RowsAffected()
	if err != nil {
		return budget.ChargeResult{}, err
	}
	if inserted > 0 && remote {
		// Single authoritative row: atomic accumulation across all replicas.
		if _, err := tx.ExecContext(ctx,
			`UPDATE harness_remote_budget
			    SET used_tokens = used_tokens + $1, used_cost = used_cost + $2
			  WHERE id = 1`, tokensIn+tokensOut, costCNY); err != nil {
			return budget.ChargeResult{}, err
		}
	}

	charge, err := aggregate(ctx, tx, taskID, startedAt, spec)
	if err != nil {
		return budget.ChargeResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return budget.ChargeResult{}, err
	}
	if inserted == 0 {
		charge.Exceeded, charge.Reason = false, ""
	}
	return charge, nil
}

func aggregate(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, taskID string, startedAt time.Time, spec contract.BudgetSpec) (budget.ChargeResult, error) {
	var steps, tokens int
	var cost float64
	err := q.QueryRowContext(ctx,
		`SELECT COUNT(*), COALESCE(SUM(tokens_in + tokens_out), 0), COALESCE(SUM(cost_cny), 0)
		   FROM harness_ledger_charges WHERE task_id=$1`, taskID).Scan(&steps, &tokens, &cost)
	if err != nil {
		return budget.ChargeResult{}, err
	}
	wallMS := time.Since(startedAt).Milliseconds()
	res := budget.ChargeResult{
		TokensUsed: tokens, CostCNY: cost, Steps: steps, WallClockMS: wallMS,
	}
	switch {
	case steps > spec.MaxSteps:
		res.Exceeded, res.Reason = true, "MAX_STEPS"
	case tokens > spec.MaxTokens:
		res.Exceeded, res.Reason = true, "MAX_TOKENS"
	case cost > spec.MaxCostCNY:
		res.Exceeded, res.Reason = true, "MAX_COST"
	case wallMS > int64(spec.MaxWallClockSec)*1000:
		res.Exceeded, res.Reason = true, "MAX_WALL_CLOCK"
	}
	return res, nil
}

func (l *Ledger) Snapshot(taskID string) (budget.ChargeResult, contract.BudgetSpec, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var specJSON string
	var startedAt time.Time
	err := l.db.QueryRowContext(ctx,
		`SELECT spec_json, started_at FROM harness_task_budget WHERE task_id=$1`, taskID).Scan(&specJSON, &startedAt)
	if err != nil {
		return budget.ChargeResult{}, contract.BudgetSpec{}, false
	}
	var spec contract.BudgetSpec
	if err := json.Unmarshal([]byte(specJSON), &spec); err != nil {
		return budget.ChargeResult{}, contract.BudgetSpec{}, false
	}
	charge, err := aggregate(ctx, l.db, taskID, startedAt, spec)
	if err != nil {
		return budget.ChargeResult{}, contract.BudgetSpec{}, false
	}
	return charge, spec, true
}

func (l *Ledger) Settle(taskID string) (budget.ChargeResult, bool) {
	charge, _, ok := l.Snapshot(taskID)
	if !ok {
		return budget.ChargeResult{}, false
	}
	_, err := l.db.Exec(
		`UPDATE harness_task_budget SET settled_at = COALESCE(settled_at, NOW()) WHERE task_id=$1`, taskID)
	if err != nil {
		return budget.ChargeResult{}, false
	}
	return charge, true
}

func (l *Ledger) RemoteExhausted() bool {
	_, _, _, _, exhausted := l.GlobalUsage()
	return exhausted
}

func (l *Ledger) GlobalUsage() (usedTokens, capTokens int, usedCost, capCost float64, exhausted bool) {
	_ = l.db.QueryRow(
		`SELECT used_tokens, cap_tokens, used_cost, cap_cost FROM harness_remote_budget WHERE id=1`).
		Scan(&usedTokens, &capTokens, &usedCost, &capCost)
	return usedTokens, capTokens, usedCost, capCost,
		(capTokens > 0 && usedTokens >= capTokens) || (capCost > 0 && usedCost >= capCost)
}

// ReclaimExpired removes settled task budgets past TTL; charge history is kept
// in harness_ledger_charges for audit and idempotency.
func (l *Ledger) ReclaimExpired(ctx context.Context) (int64, error) {
	l.mu.Lock()
	ttl := l.ttl
	l.mu.Unlock()
	res, err := l.db.ExecContext(ctx,
		`DELETE FROM harness_task_budget
		  WHERE settled_at IS NOT NULL AND settled_at < NOW() - ($1 * INTERVAL '1 second')`,
		ttl.Seconds())
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err == nil {
		l.mu.Lock()
		l.reclaimedTotal += n
		l.mu.Unlock()
	}
	return n, err
}

func (l *Ledger) Stats() budget.Stats {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, _ = l.ReclaimExpired(ctx)
	var tasks, settled int
	_ = l.db.QueryRowContext(ctx,
		`SELECT COUNT(*), COUNT(settled_at) FROM harness_task_budget`).Scan(&tasks, &settled)
	l.mu.Lock()
	defer l.mu.Unlock()
	return budget.Stats{
		Tasks:     tasks,
		Settled:   settled,
		Reclaimed: l.reclaimedTotal,
		TTLSec:    int(l.ttl / time.Second),
		MaxTasks:  0, // PostgreSQL retention is time-based, not capped by count
	}
}

func (l *Ledger) Close() {}

var _ budget.LedgerStore = (*Ledger)(nil)
