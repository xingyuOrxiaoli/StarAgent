// Package eval runs the fixed benchmark suite against the Agent Loop.
// Rule assertions only (no LLM-as-judge in MVP) so CI regressions are deterministic.
package eval

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/xingyuOrxiaoli/StarAgent/internal/agent"
	"github.com/xingyuOrxiaoli/StarAgent/internal/budget"
	"github.com/xingyuOrxiaoli/StarAgent/internal/contract"
	"github.com/xingyuOrxiaoli/StarAgent/internal/executor"
	"github.com/xingyuOrxiaoli/StarAgent/internal/model"
	"github.com/xingyuOrxiaoli/StarAgent/internal/ratelimit"
	"github.com/xingyuOrxiaoli/StarAgent/internal/store"
)

// Case is one benchmark task with deterministic assertions.
type Case struct {
	ID                 string            `json:"id"`
	Category           string            `json:"category"`
	Fixture            string            `json:"fixture"`
	Instruction        string            `json:"instruction"`
	ExpectedFields     map[string]string `json:"expected_fields"`
	ExpectedFacts      []string          `json:"expected_facts"`
	ExpectAskHuman     bool              `json:"expect_ask_human"`
	ExpectCircuitBreak bool              `json:"expect_circuit_break"`
	MaxSteps           int               `json:"max_steps"`
}

// CaseResult is the per-case verdict used for bad-case attribution.
type CaseResult struct {
	CaseID     string  `json:"case_id"`
	Category   string  `json:"category"`
	Passed     bool    `json:"passed"`
	Reason     string  `json:"reason,omitempty"`
	Steps      int     `json:"steps"`
	Tokens     int     `json:"tokens"`
	CostCNY    float64 `json:"cost_cny"`
	DurationMS int64   `json:"duration_ms"`
}

// Report is the scorecard compared across baseline / optimized runs.
type Report struct {
	RunID            string       `json:"run_id"`
	Policy           string       `json:"policy"`
	Total            int          `json:"total"`
	Passed           int          `json:"passed"`
	SuccessRate      float64      `json:"success_rate"`
	AvgSteps         float64      `json:"avg_steps"`
	AvgTokens        float64      `json:"avg_tokens"`
	TotalCostCNY     float64      `json:"total_cost_cny"`
	CircuitBreakRate float64      `json:"circuit_break_rate"`
	P95DurationMS    int64        `json:"p95_duration_ms"`
	Results          []CaseResult `json:"results"`
}

// Factory builds a ModelRouter + executor pair for one case and returns a cleanup func.
// Tests inject deterministic stubs; live runs construct real local/remote channels + rod pool.
type Factory func(c Case) (*model.Router, executor.Executor, func())

// LoadCases reads JSONL, skipping blank lines and _note metadata lines.
func LoadCases(path string) ([]Case, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var cases []Case
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, `{"_note"`) {
			continue
		}
		var c Case
		if err := json.Unmarshal([]byte(line), &c); err != nil {
			return nil, fmt.Errorf("%s: %w", line, err)
		}
		cases = append(cases, c)
	}
	return cases, sc.Err()
}

// Run executes all cases and produces the scorecard, persisting it when store != nil.
func Run(runID, policy string, cases []Case, factory Factory, st *store.Store) (Report, error) {
	rep := Report{RunID: runID, Policy: policy, Total: len(cases)}
	var durations []int64
	circuits := 0

	for _, c := range cases {
		router, ex, cleanup := factory(c)
		ledger := budget.NewLedger(200000, 10)
		router.Budget = ledger
		stLocal, err := store.Open(":memory:")
		if err != nil {
			cleanup()
			return rep, err
		}
		loop := &agent.Loop{
			Router:  router,
			Exec:    ex,
			Ledger:  ledger,
			Limiter: ratelimit.New(6000, 600000, 4),
			Store:   stLocal,
		}
		spec := contract.DefaultBudget()
		if c.MaxSteps > 0 {
			spec.MaxSteps = c.MaxSteps
		}
		req := contract.TaskRequest{TaskID: c.ID, SessionID: "eval", Instruction: c.Instruction, Budget: spec}
		start := time.Now()
		out, runErr := loop.Run(context.Background(), req)
		elapsed := time.Since(start).Milliseconds()
		durations = append(durations, elapsed)
		steps, _ := stLocal.Steps(c.ID)
		_ = stLocal.Close()
		cleanup()

		tokens, cost := UsageOf(steps)
		passed, reason := assertCase(c, out, runErr)
		if strings.Contains(out, "熔断") || strings.Contains(out, "转人工") {
			circuits++
		}
		rep.AvgSteps += float64(len(steps))
		rep.AvgTokens += float64(tokens)
		rep.TotalCostCNY += cost
		rep.Results = append(rep.Results, CaseResult{
			CaseID: c.ID, Category: c.Category, Passed: passed, Reason: reason,
			Steps: len(steps), Tokens: tokens, CostCNY: cost, DurationMS: elapsed,
		})
	}
	if rep.Total > 0 {
		rep.SuccessRate = float64(rep.Passed) / float64(rep.Total)
		rep.AvgSteps /= float64(rep.Total)
		rep.AvgTokens /= float64(rep.Total)
		rep.CircuitBreakRate = float64(circuits) / float64(rep.Total)
	}
	for _, r := range rep.Results {
		if r.Passed {
			rep.Passed++
		}
	}
	if rep.Total > 0 {
		rep.SuccessRate = float64(rep.Passed) / float64(rep.Total)
	}
	sort.Slice(durations, func(i, j int) bool { return durations[i] < durations[j] })
	if len(durations) > 0 {
		idx := (len(durations) - 1) * 95 / 100
		rep.P95DurationMS = durations[idx]
	}
	if st != nil {
		_ = st.SaveEvalRun(rep.RunID, rep.Policy, rep)
	}
	return rep, nil
}

func UsageOf(steps []contract.StepTrace) (int, float64) {
	tokens, cost := 0, 0.0
	for _, s := range steps {
		tokens += s.TokensIn + s.TokensOut
		cost += s.CostCNY
	}
	return tokens, cost
}

func assertCase(c Case, out string, runErr error) (bool, string) {
	if runErr != nil {
		return false, "runtime error: " + runErr.Error()
	}
	if c.ExpectCircuitBreak {
		if strings.Contains(out, "熔断") || strings.Contains(out, "MAX_STEPS") {
			return true, ""
		}
		return false, "expected circuit break, got: " + out
	}
	if c.ExpectAskHuman {
		if strings.Contains(out, "转人工") || strings.Contains(out, "NEED_HUMAN") {
			return true, ""
		}
		return false, "expected ask_human, got: " + out
	}
	for k, v := range c.ExpectedFields {
		if !strings.Contains(out, k+"="+v) && !strings.Contains(out, v) {
			return false, "missing field " + k + "=" + v
		}
	}
	for _, f := range c.ExpectedFacts {
		if !strings.Contains(out, f) {
			return false, "missing fact " + f
		}
	}
	return true, ""
}
