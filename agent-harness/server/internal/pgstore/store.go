// Package pgstore implements store.TaskStore and store.LeaseStore on PostgreSQL
// for multi-replica cluster mode. All writes are idempotent by (task_id, step_seq).
package pgstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/xingyuOrxiaoli/StarAgent/internal/contract"
)

// Store wraps a shared PostgreSQL handle.
type Store struct {
	db *sql.DB
}

// Open connects to PostgreSQL and initializes the harness schema.
func Open(dsn string) (*Store, error) {
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(16)
	db.SetMaxIdleConns(4)
	db.SetConnMaxLifetime(30 * time.Minute)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, err
	}
	s := &Store{db: db}
	if err := s.initSchema(ctx); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

// DB exposes the shared pool for the cluster ledger.
func (s *Store) DB() *sql.DB { return s.db }

func (s *Store) initSchema(ctx context.Context) error {
	const schema = `
CREATE TABLE IF NOT EXISTS harness_tasks (
    task_id       TEXT PRIMARY KEY,
    session_id    TEXT NOT NULL,
    instruction   TEXT NOT NULL,
    status        TEXT NOT NULL,
    result        TEXT NOT NULL DEFAULT '',
    owner_replica TEXT NOT NULL DEFAULT '',
    lease_until   TIMESTAMPTZ,
    attempt       INTEGER NOT NULL DEFAULT 0,
    created_at    TIMESTAMPTZ NOT NULL,
    updated_at    TIMESTAMPTZ NOT NULL
);
CREATE TABLE IF NOT EXISTS harness_trace_steps (
    task_id     TEXT NOT NULL,
    step_seq    INTEGER NOT NULL,
    phase       TEXT NOT NULL,
    payload     TEXT NOT NULL,
    created_at  TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (task_id, step_seq)
);
CREATE TABLE IF NOT EXISTS harness_eval_runs (
    run_id      TEXT PRIMARY KEY,
    policy      TEXT NOT NULL,
    report_json TEXT NOT NULL,
    created_at  TIMESTAMPTZ NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_harness_tasks_created ON harness_tasks(created_at DESC);
CREATE INDEX IF NOT EXISTS idx_harness_tasks_lease ON harness_tasks(status, lease_until);
CREATE INDEX IF NOT EXISTS idx_harness_trace_task ON harness_trace_steps(task_id, step_seq);
`
	_, err := s.db.ExecContext(ctx, schema)
	return err
}

func (s *Store) Ping() error { return s.db.Ping() }

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) CreateTask(req contract.TaskRequest) error {
	now := time.Now().UTC()
	_, err := s.db.Exec(
		`INSERT INTO harness_tasks(task_id, session_id, instruction, status, created_at, updated_at)
		 VALUES($1, $2, $3, 'created', $4, $4) ON CONFLICT (task_id) DO NOTHING`,
		req.TaskID, req.SessionID, req.Instruction, now)
	return err
}

func (s *Store) UpdateTaskStatus(taskID, status, result string) error {
	_, err := s.db.Exec(
		`UPDATE harness_tasks SET status=$2, result=$3, updated_at=NOW() WHERE task_id=$1`,
		taskID, status, result)
	return err
}

func (s *Store) GetTask(taskID string) (*contract.TaskRecord, error) {
	var r contract.TaskRecord
	err := s.db.QueryRow(
		`SELECT task_id, session_id, instruction, status, result, created_at, updated_at
		 FROM harness_tasks WHERE task_id=$1`, taskID,
	).Scan(&r.TaskID, &r.SessionID, &r.Instruction, &r.Status, &r.Result, &r.CreatedAt, &r.UpdatedAt)
	if err != nil {
		return nil, err
	}
	return &r, nil
}

func (s *Store) ListTasks(limit int) ([]contract.TaskRecord, error) {
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	rows, err := s.db.Query(
		`SELECT task_id, session_id, instruction, status, result, created_at, updated_at
		 FROM harness_tasks ORDER BY created_at DESC LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []contract.TaskRecord
	for rows.Next() {
		var r contract.TaskRecord
		if err := rows.Scan(&r.TaskID, &r.SessionID, &r.Instruction, &r.Status, &r.Result, &r.CreatedAt, &r.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) AppendStep(step contract.StepTrace) error {
	payload, err := json.Marshal(step)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(
		`INSERT INTO harness_trace_steps(task_id, step_seq, phase, payload, created_at)
		 VALUES($1, $2, $3, $4, NOW()) ON CONFLICT (task_id, step_seq) DO NOTHING`,
		step.TaskID, step.StepSeq, step.Phase, string(payload))
	return err
}

func (s *Store) Steps(taskID string) ([]contract.StepTrace, error) {
	rows, err := s.db.Query(
		`SELECT payload FROM harness_trace_steps WHERE task_id=$1 ORDER BY step_seq ASC`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []contract.StepTrace
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var st contract.StepTrace
		if err := json.Unmarshal([]byte(raw), &st); err != nil {
			return nil, fmt.Errorf("decode trace: %w", err)
		}
		out = append(out, st)
	}
	return out, rows.Err()
}

func (s *Store) GetEvalRun(runID string) (string, error) {
	var raw string
	err := s.db.QueryRow(`SELECT report_json FROM harness_eval_runs WHERE run_id=$1`, runID).Scan(&raw)
	return raw, err
}

func (s *Store) SaveEvalRun(runID, policy string, report any) error {
	b, err := json.Marshal(report)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(
		`INSERT INTO harness_eval_runs(run_id, policy, report_json, created_at)
		 VALUES($1, $2, $3, NOW())
		 ON CONFLICT (run_id) DO UPDATE SET policy=EXCLUDED.policy, report_json=EXCLUDED.report_json, created_at=NOW()`,
		runID, policy, string(b))
	return err
}

// TryAcquireLease atomically assigns one replica as the task owner. Only created
// tasks or running tasks with an expired lease can be acquired.
func (s *Store) TryAcquireLease(ctx context.Context, taskID, replicaID string, ttl time.Duration) (bool, error) {
	res, err := s.db.ExecContext(ctx,
		`UPDATE harness_tasks
		    SET owner_replica=$1,
		        lease_until=NOW() + ($3 * INTERVAL '1 second'),
		        status='running', attempt=attempt+1, updated_at=NOW()
		  WHERE task_id=$2
		    AND (status='created' OR (status='running' AND lease_until < NOW()))`,
		replicaID, taskID, ttl.Seconds())
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// RenewLease extends ownership only if this replica still owns the task.
func (s *Store) RenewLease(ctx context.Context, taskID, replicaID string, ttl time.Duration) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE harness_tasks
		    SET lease_until=NOW() + ($3 * INTERVAL '1 second'), updated_at=NOW()
		  WHERE task_id=$1 AND owner_replica=$2 AND status='running'`,
		taskID, replicaID, ttl.Seconds())
	return err
}

// MarkCancelled transitions an active task to cancelled for cross-replica visibility.
func (s *Store) MarkCancelled(ctx context.Context, taskID string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE harness_tasks
		    SET status='cancelled', result='cancelled by user', lease_until=NULL, updated_at=NOW()
		  WHERE task_id=$1 AND status IN ('created','running')`, taskID)
	return err
}

// Status returns the persisted task status for cross-replica cancellation fallback.
func (s *Store) Status(ctx context.Context, taskID string) (string, error) {
	var status string
	err := s.db.QueryRowContext(ctx, `SELECT status FROM harness_tasks WHERE task_id=$1`, taskID).Scan(&status)
	return status, err
}

// State returns both status and owner_replica in one query so a running Loop can
// detect cross-replica cancellation and lease takeover before its next step.
func (s *Store) State(ctx context.Context, taskID string) (string, string, error) {
	var status, owner string
	err := s.db.QueryRowContext(ctx, `SELECT status, owner_replica FROM harness_tasks WHERE task_id=$1`, taskID).Scan(&status, &owner)
	return status, owner, err
}

// ExpireLeases terminates only tasks that have exhausted maxAttempts. Tasks with
// remaining attempts keep status='running' with an expired lease_until so another
// replica can take over via TryAcquireLease; with maxAttempts=1 the phase-1
// fail-fast LEASE_EXPIRED semantics are preserved.
func (s *Store) ExpireLeases(ctx context.Context, maxAttempts int) (int64, error) {
	if maxAttempts < 1 {
		maxAttempts = 1
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE harness_tasks
		    SET status='failed', result='LEASE_EXPIRED', lease_until=NULL, updated_at=NOW()
		  WHERE status='running' AND lease_until IS NOT NULL AND lease_until < NOW()
		    AND attempt >= $1`, maxAttempts)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
