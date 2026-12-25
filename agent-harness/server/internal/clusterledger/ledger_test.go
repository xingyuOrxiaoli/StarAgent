//go:build integration

package clusterledger

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/xingyuOrxiaoli/StarAgent/internal/contract"
)

func testDB(t *testing.T, dsn string) *sql.DB {
	t.Helper()
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Ping(); err != nil {
		db.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func openTestLedger(t *testing.T) *Ledger {
	t.Helper()
	dsn := os.Getenv("HARNESS_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("HARNESS_TEST_POSTGRES_DSN not set")
	}
	l, err := New(testDB(t, dsn), 100, 1.0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return l
}

func TestClusterLedgerIdempotencyAndGlobalBudget(t *testing.T) {
	l := openTestLedger(t)
	id := fmt.Sprintf("cl-test-%d", time.Now().UnixNano())
	spec := contract.BudgetSpec{MaxSteps: 2, MaxTokens: 1000, MaxCostCNY: 0.5, MaxWallClockSec: 60}
	t.Cleanup(func() {
		_, _ = l.db.Exec(`DELETE FROM harness_ledger_charges WHERE task_id=$1`, id)
		_, _ = l.db.Exec(`DELETE FROM harness_task_budget WHERE task_id=$1`, id)
		_, _ = l.db.Exec(`UPDATE harness_remote_budget SET used_tokens=0, used_cost=0, cap_tokens=200000, cap_cost=5.0 WHERE id=1`)
	})

	if _, err := l.db.Exec(`UPDATE harness_remote_budget SET used_tokens=0, used_cost=0, cap_tokens=100, cap_cost=1.0 WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	if err := l.Reserve(id, spec); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := l.Snapshot(id); !ok {
		t.Fatal("reserve not visible")
	}
	for i := 1; i <= 2; i++ {
		if _, err := l.Charge(id, i, 30, 20, 0.01, true); err != nil {
			t.Fatal(err)
		}
	}
	// Duplicate step must not double-charge or double-count global remote usage.
	res, err := l.Charge(id, 1, 30, 20, 0.01, true)
	if err != nil || res.TokensUsed != 100 || res.Steps != 2 {
		t.Fatalf("idempotency failed: %+v err=%v", res, err)
	}
	usedTokens, capTokens, usedCost, capCost, _ := l.GlobalUsage()
	if usedTokens != 100 || capTokens != 100 || usedCost != 0.02 || capCost != 1.0 {
		t.Fatalf("unexpected global usage: %d/%d %f/%f", usedTokens, capTokens, usedCost, capCost)
	}
	if !l.RemoteExhausted() {
		t.Fatal("remote token cap should be exhausted")
	}
	res, err = l.Charge(id, 3, 30, 20, 0.01, false)
	if err != nil || !res.Exceeded || res.Reason != "MAX_STEPS" {
		t.Fatalf("expected MAX_STEPS circuit break, got %+v err=%v", res, err)
	}
	if _, ok := l.Settle(id); !ok {
		t.Fatal("settle failed")
	}
	if _, err := l.ReclaimExpired(context.Background()); err != nil {
		t.Fatal(err)
	}
}
