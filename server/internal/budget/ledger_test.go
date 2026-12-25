package budget

import (
	"testing"

	"github.com/xingyuOrxiaoli/StarAgent/internal/contract"
)

func TestReserveChargeSettleAndIdempotency(t *testing.T) {
	l := NewLedger(100000, 10.0)
	spec := contract.BudgetSpec{MaxSteps: 3, MaxTokens: 1000, MaxWallClockSec: 60, MaxCostCNY: 0.5}
	if err := l.Reserve("t1", spec); err != nil {
		t.Fatal(err)
	}
	if err := l.Reserve("t1", spec); err != nil {
		t.Fatal("duplicate reserve must be idempotent")
	}
	for i := 1; i <= 3; i++ {
		if _, err := l.Charge("t1", i, 100, 50, 0.01, true); err != nil {
			t.Fatal(err)
		}
	}
	// duplicate step charge must not double-count
	res, err := l.Charge("t1", 1, 100, 50, 0.01, true)
	if err != nil {
		t.Fatal(err)
	}
	if res.TokensUsed != 450 || res.Steps != 3 {
		t.Fatalf("idempotency failed: %+v", res)
	}
	final, ok := l.Settle("t1")
	if !ok || final.CostCNY != 0.03 || final.TokensUsed != 450 {
		t.Fatalf("unexpected settle: %+v ok=%v", final, ok)
	}
}

func TestHardCeilingExceeded(t *testing.T) {
	l := NewLedger(100000, 10.0)
	spec := contract.BudgetSpec{MaxSteps: 2, MaxTokens: 1000, MaxWallClockSec: 60, MaxCostCNY: 0.5}
	_ = l.Reserve("t2", spec)
	_, _ = l.Charge("t2", 1, 100, 20, 0.01, true)
	res, err := l.Charge("t2", 2, 100, 20, 0.01, true)
	if err != nil {
		t.Fatal(err)
	}
	// step 3 exceeds MaxSteps=2
	res, err = l.Charge("t2", 3, 100, 20, 0.01, true)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Exceeded || res.Reason != "MAX_STEPS" {
		t.Fatalf("expected MAX_STEPS熔断, got %+v", res)
	}
}

func TestRemoteExhaustedSignal(t *testing.T) {
	l := NewLedger(100, 10.0)
	if l.RemoteExhausted() {
		t.Fatal("fresh ledger should not be exhausted")
	}
	spec := contract.BudgetSpec{MaxSteps: 10, MaxTokens: 1000, MaxWallClockSec: 60, MaxCostCNY: 1}
	_ = l.Reserve("t3", spec)
	_, _ = l.Charge("t3", 1, 60, 40, 0.01, true)
	if !l.RemoteExhausted() {
		t.Fatal("remote token cap should trigger backoff")
	}
}
