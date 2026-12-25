//go:build integration

package pgstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/xingyuOrxiaoli/StarAgent/internal/contract"
)

func openTestStore(t *testing.T) *Store {
	t.Helper()
	dsn := os.Getenv("HARNESS_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("HARNESS_TEST_POSTGRES_DSN not set")
	}
	s, err := Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestTaskStoreIdempotencyAndLease(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	id := fmt.Sprintf("pg-test-%d", time.Now().UnixNano())
	t.Cleanup(func() {
		_, _ = s.DB().Exec(`DELETE FROM harness_trace_steps WHERE task_id=$1`, id)
		_, _ = s.DB().Exec(`DELETE FROM harness_eval_runs WHERE run_id=$1`, id)
		_, _ = s.DB().Exec(`DELETE FROM harness_tasks WHERE task_id=$1`, id)
	})
	req := contract.TaskRequest{TaskID: id, SessionID: "s1", Instruction: "集群测试"}

	if err := s.CreateTask(req); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateTask(req); err != nil {
		t.Fatal("create task must be idempotent")
	}
	// Two replicas race for ownership: only one may acquire.
	ok1, err := s.TryAcquireLease(ctx, id, "replica-1", 30*time.Second)
	if err != nil || !ok1 {
		t.Fatalf("replica-1 should acquire lease: ok=%v err=%v", ok1, err)
	}
	ok2, err := s.TryAcquireLease(ctx, id, "replica-2", 30*time.Second)
	if err != nil || ok2 {
		t.Fatalf("replica-2 must not steal active lease: ok=%v err=%v", ok2, err)
	}
	if err := s.RenewLease(ctx, id, "replica-2", 30*time.Second); err != nil {
		t.Fatal(err)
	}
	if status, err := s.Status(ctx, id); err != nil || status != contract.TaskRunning {
		t.Fatalf("unexpected status: %s %v", status, err)
	}

	step := contract.StepTrace{TaskID: id, StepSeq: 1, Phase: "plan", Decision: "ok"}
	if err := s.AppendStep(step); err != nil {
		t.Fatal(err)
	}
	if err := s.AppendStep(step); err != nil {
		t.Fatal(err)
	}
	steps, err := s.Steps(id)
	if err != nil || len(steps) != 1 {
		t.Fatalf("trace must be idempotent: steps=%d err=%v", len(steps), err)
	}

	if err := s.MarkCancelled(ctx, id); err != nil {
		t.Fatal(err)
	}
	rec, err := s.GetTask(id)
	if err != nil || rec.Status != contract.TaskCancelled {
		t.Fatalf("expected cancelled task, got %+v err=%v", rec, err)
	}
	if err := s.UpdateTaskStatus(id, contract.TaskSucceeded, "done"); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveEvalRun(id, "hybrid", map[string]any{"passed": 1}); err != nil {
		t.Fatal(err)
	}
	raw, err := s.GetEvalRun(id)
	if err != nil || raw == "" {
		t.Fatalf("eval run missing: %v", err)
	}
}

func TestExpireLeasesMarksFailed(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	id := fmt.Sprintf("pg-expire-%d", time.Now().UnixNano())
	t.Cleanup(func() { _, _ = s.DB().Exec(`DELETE FROM harness_tasks WHERE task_id=$1`, id) })
	if err := s.CreateTask(contract.TaskRequest{TaskID: id, SessionID: "s1", Instruction: "租约超时"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.TryAcquireLease(ctx, id, "replica-1", 30*time.Second); err != nil {
		t.Fatal(err)
	}
	// Force expiry to test the sweeper without waiting 30s.
	if _, err := s.DB().ExecContext(ctx, `UPDATE harness_tasks SET lease_until=NOW() - INTERVAL '1 second' WHERE task_id=$1`, id); err != nil {
		t.Fatal(err)
	}
	n, err := s.ExpireLeases(ctx)
	if err != nil || n < 1 {
		t.Fatalf("expected expired lease to be marked failed: n=%d err=%v", n, err)
	}
	status, err := s.Status(ctx, id)
	if err != nil || status != contract.TaskFailed {
		t.Fatalf("expected failed, got %s %v", status, err)
	}
	if _, err := s.GetTask("missing-" + id); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("expected sql.ErrNoRows, got %v", err)
	}
}
