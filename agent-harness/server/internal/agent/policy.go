package agent

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"time"

	"github.com/xingyuOrxiaoli/StarAgent/internal/budget"
	"github.com/xingyuOrxiaoli/StarAgent/internal/contract"
)

// GuardVerdict is the convergence decision before each step.
type GuardVerdict struct {
	Stop   bool
	Reason string
	Action string // continue | circuit_break | human_takeover
}

// PolicyGuard combines the three hard budgets with two loop signals:
// action-signature hash repetition and page-state no-progress detection.
type PolicyGuard struct {
	startedAt       time.Time
	actionCounts    map[string]int
	noProgressCount int
	lastStateHash   string
}

// NewPolicyGuard creates a guard for one task.
func NewPolicyGuard() *PolicyGuard {
	return &PolicyGuard{startedAt: time.Now(), actionCounts: map[string]int{}}
}

// Check evaluates budget ceilings and loop signals before executing the next action.
func (g *PolicyGuard) Check(task contract.TaskRequest, charge budget.ChargeResult, snap *contract.PageSnapshot, action contract.Action) GuardVerdict {
	switch {
	case charge.Steps >= task.Budget.MaxSteps:
		return GuardVerdict{Stop: true, Reason: "MAX_STEPS", Action: "circuit_break"}
	case charge.TokensUsed >= task.Budget.MaxTokens:
		return GuardVerdict{Stop: true, Reason: "MAX_TOKENS", Action: "circuit_break"}
	case charge.CostCNY >= task.Budget.MaxCostCNY:
		return GuardVerdict{Stop: true, Reason: "MAX_COST", Action: "circuit_break"}
	case time.Since(g.startedAt).Seconds() >= float64(task.Budget.MaxWallClockSec):
		return GuardVerdict{Stop: true, Reason: "MAX_WALL_CLOCK", Action: "circuit_break"}
	}

	if snap != nil {
		if snap.StateHash == g.lastStateHash {
			g.noProgressCount++
		} else {
			g.noProgressCount = 0
			g.lastStateHash = snap.StateHash
		}
		if g.noProgressCount >= 3 {
			return GuardVerdict{Stop: true, Reason: "NO_PROGRESS_LOOP", Action: "circuit_break"}
		}
	}

	sig := actionSignature(action)
	g.actionCounts[sig]++
	if g.actionCounts[sig] >= 3 {
		return GuardVerdict{Stop: true, Reason: "REPEATED_ACTION_LOOP", Action: "circuit_break"}
	}

	if action.RequireConfirm {
		return GuardVerdict{Stop: true, Reason: "HUMAN_CONFIRM_REQUIRED", Action: "human_takeover"}
	}
	return GuardVerdict{Action: "continue"}
}

// FinishResult explains why a task stopped, including failure attribution.
func FinishResult(v GuardVerdict, steps int) string {
	if !v.Stop {
		return fmt.Sprintf("任务完成（%d 步）", steps)
	}
	return fmt.Sprintf("熔断/转人工：%s（%d 步）", v.Reason, steps)
}

func actionSignature(a contract.Action) string {
	raw := fmt.Sprintf("%s|%s|%s|%s", a.Type, a.Ref, a.Value, a.URL)
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:8])
}
