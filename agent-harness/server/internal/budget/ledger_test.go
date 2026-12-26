package budget

import (
	"testing"
	"time"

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

func TestSettledAccountTTLReclaim(t *testing.T) {
	l := NewLedgerWithPolicy(time.Second, 100, 1000, 10.0)
	spec := contract.BudgetSpec{MaxSteps: 3, MaxTokens: 1000, MaxWallClockSec: 60, MaxCostCNY: 0.5}
	if err := l.Reserve("ttl-1", spec); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Charge("ttl-1", 1, 60, 40, 0.01, true); err != nil {
		t.Fatal(err)
	}
	if _, ok := l.Settle("ttl-1"); !ok {
		t.Fatal("settle failed")
	}
	// Repeated settle must not extend the TTL window.
	_, _ = l.Settle("ttl-1")

	// Before TTL: usage stays queryable.
	if _, _, ok := l.Snapshot("ttl-1"); !ok {
		t.Fatal("settled account should remain before TTL")
	}
	l.mu.Lock()
	l.tasks["ttl-1"].SettledAt = time.Now().Add(-2 * time.Second)
	l.mu.Unlock()
	if n := l.Sweep(); n != 1 {
		t.Fatalf("expected 1 reclaimed account, got %d", n)
	}
	if _, _, ok := l.Snapshot("ttl-1"); ok {
		t.Fatal("expired account should be reclaimed")
	}
	// Global remote counters are cumulative and must survive reclamation.
	usedTokens, _, usedCost, _, _ := l.GlobalUsage()
	if usedTokens != 100 || usedCost != 0.01 {
		t.Fatalf("global remote usage must not be reset by TTL reclaim: tokens=%d cost=%f", usedTokens, usedCost)
	}
	st := l.Stats()
	if st.Tasks != 0 || st.Reclaimed != 1 || st.TTLSec != 1 {
		t.Fatalf("unexpected stats: %+v", st)
	}
}

func TestActiveAccountProtectedAndStaleReclaimed(t *testing.T) {
	l := NewLedgerWithPolicy(100*time.Millisecond, 100, 1000, 10.0)
	spec := contract.BudgetSpec{MaxSteps: 3, MaxTokens: 1000, MaxWallClockSec: 1, MaxCostCNY: 0.5}
	_ = l.Reserve("active", spec)
	// Past TTL but still within wall-clock ceiling: active account must survive.
	time.Sleep(120 * time.Millisecond)
	if n := l.Sweep(); n != 0 {
		t.Fatalf("active account must not be reclaimed at TTL, got %d", n)
	}
	if _, _, ok := l.Snapshot("active"); !ok {
		t.Fatal("active account disappeared")
	}
	// Past TTL + wall-clock ceiling + grace: abandoned account is reclaimed.
	l.mu.Lock()
	l.tasks["active"].UpdatedAt = time.Now().Add(-(100*time.Millisecond + 1*time.Second + staleGracePeriod + time.Second))
	l.mu.Unlock()
	if n := l.Sweep(); n != 1 {
		t.Fatalf("expected stale account reclaim, got %d", n)
	}
	st := l.Stats()
	if st.Tasks != 0 || st.StaleReclaimed != 1 {
		t.Fatalf("unexpected stale stats: %+v", st)
	}
}

func TestSettledCapacityCapEvictsOldest(t *testing.T) {
	l := NewLedgerWithPolicy(time.Hour, 2, 1000, 10.0)
	spec := contract.BudgetSpec{MaxSteps: 3, MaxTokens: 1000, MaxWallClockSec: 60, MaxCostCNY: 0.5}
	for _, id := range []string{"oldest", "middle", "newest"} {
		_ = l.Reserve(id, spec)
		_, _ = l.Settle(id)
		time.Sleep(2 * time.Millisecond)
	}
	st := l.Stats()
	if st.Tasks != 2 || st.Reclaimed != 1 {
		t.Fatalf("expected cap=2 with 1 eviction, got %+v", st)
	}
	if _, _, ok := l.Snapshot("oldest"); ok {
		t.Fatal("oldest settled account should have been evicted")
	}
	if _, _, ok := l.Snapshot("newest"); !ok {
		t.Fatal("newest settled account should remain")
	}
}

func TestJanitorReclaimsAndStops(t *testing.T) {
	l := NewLedgerWithPolicy(60*time.Millisecond, 100, 1000, 10.0)
	spec := contract.BudgetSpec{MaxSteps: 3, MaxTokens: 1000, MaxWallClockSec: 60, MaxCostCNY: 0.5}
	_ = l.Reserve("janitor-task", spec)
	_, _ = l.Settle("janitor-task")
	l.StartJanitor(20 * time.Millisecond)
	defer l.Close()

	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if l.Stats().Tasks == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("janitor did not reclaim expired account")
}
