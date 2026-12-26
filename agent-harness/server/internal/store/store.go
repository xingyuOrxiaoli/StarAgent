// Package store persists tasks, step traces and eval runs in local SQLite.
// (task_id, step_seq) is the idempotency key so retries never duplicate trace or cost.
package store

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/xingyuOrxiaoli/StarAgent/internal/contract"
	_ "modernc.org/sqlite"
)

// Store wraps a SQLite handle.
type Store struct {
	db *sql.DB
}

// Open creates the parent directory if needed and initializes schema.
func Open(path string) (*Store, error) {
	if path == "" {
		path = "./data/harness.db"
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1) // SQLite local MVP; switch to PG for V2 concurrency
	if _, err := db.Exec("PRAGMA journal_mode=WAL;"); err != nil {
		db.Close()
		return nil, err
	}
	s := &Store{db: db}
	if err := s.initSchema(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) initSchema() error {
	const schema = `
CREATE TABLE IF NOT EXISTS tasks (
    task_id     TEXT PRIMARY KEY,
    session_id  TEXT NOT NULL,
    instruction TEXT NOT NULL,
    status      TEXT NOT NULL,
    result      TEXT,
    created_at  TEXT NOT NULL,
    updated_at  TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS trace_steps (
    task_id     TEXT NOT NULL,
    step_seq    INTEGER NOT NULL,
    phase       TEXT NOT NULL,
    payload     TEXT NOT NULL,
    created_at  TEXT NOT NULL,
    PRIMARY KEY (task_id, step_seq)
);
CREATE TABLE IF NOT EXISTS eval_runs (
    run_id      TEXT PRIMARY KEY,
    policy      TEXT NOT NULL,
    report_json TEXT NOT NULL,
    created_at  TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_trace_task ON trace_steps(task_id, step_seq);
`
	_, err := s.db.Exec(schema)
	return err
}

// Close releases the handle.
func (s *Store) Close() error { return s.db.Close() }

// CreateTask inserts a task idempotently.
func (s *Store) CreateTask(req contract.TaskRequest) error {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err := s.db.Exec(
		`INSERT OR IGNORE INTO tasks(task_id, session_id, instruction, status, created_at, updated_at)
		 VALUES(?, ?, ?, 'created', ?, ?)`,
		req.TaskID, req.SessionID, req.Instruction, now, now)
	return err
}

// Ping checks that the local SQLite handle is alive (readiness probe).
func (s *Store) Ping() error {
	return s.db.Ping()
}

// UpdateTaskStatus updates terminal state and result summary.
func (s *Store) UpdateTaskStatus(taskID, status, result string) error {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err := s.db.Exec(`UPDATE tasks SET status=?, result=?, updated_at=? WHERE task_id=?`,
		status, result, now, taskID)
	return err
}

// GetTask returns one persisted task. sql.ErrNoRows means the task does not exist.
func (s *Store) GetTask(taskID string) (*contract.TaskRecord, error) {
	var r contract.TaskRecord
	var created, updated string
	err := s.db.QueryRow(
		`SELECT task_id, session_id, instruction, status, COALESCE(result,''), created_at, updated_at
		 FROM tasks WHERE task_id=?`, taskID,
	).Scan(&r.TaskID, &r.SessionID, &r.Instruction, &r.Status, &r.Result, &created, &updated)
	if err != nil {
		return nil, err
	}
	r.CreatedAt, err = time.Parse(time.RFC3339Nano, created)
	if err != nil {
		return nil, fmt.Errorf("parse created_at: %w", err)
	}
	r.UpdatedAt, err = time.Parse(time.RFC3339Nano, updated)
	if err != nil {
		return nil, fmt.Errorf("parse updated_at: %w", err)
	}
	return &r, nil
}

// ListTasks returns the most recent tasks ordered by creation time descending.
func (s *Store) ListTasks(limit int) ([]contract.TaskRecord, error) {
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	rows, err := s.db.Query(
		`SELECT task_id, session_id, instruction, status, COALESCE(result,''), created_at, updated_at
		 FROM tasks ORDER BY created_at DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []contract.TaskRecord
	for rows.Next() {
		var r contract.TaskRecord
		var created, updated string
		if err := rows.Scan(&r.TaskID, &r.SessionID, &r.Instruction, &r.Status, &r.Result, &created, &updated); err != nil {
			return nil, err
		}
		r.CreatedAt, err = time.Parse(time.RFC3339Nano, created)
		if err != nil {
			return nil, fmt.Errorf("parse created_at: %w", err)
		}
		r.UpdatedAt, err = time.Parse(time.RFC3339Nano, updated)
		if err != nil {
			return nil, fmt.Errorf("parse updated_at: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// AppendStep writes one StepTrace idempotently by (task_id, step_seq).
func (s *Store) AppendStep(step contract.StepTrace) error {
	payload, err := json.Marshal(step)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(
		`INSERT OR IGNORE INTO trace_steps(task_id, step_seq, phase, payload, created_at)
		 VALUES(?, ?, ?, ?, ?)`,
		step.TaskID, step.StepSeq, step.Phase, string(payload),
		time.Now().UTC().Format(time.RFC3339Nano))
	return err
}

// Steps returns all trace steps of a task in execution order for replay.
func (s *Store) Steps(taskID string) ([]contract.StepTrace, error) {
	rows, err := s.db.Query(
		`SELECT payload FROM trace_steps WHERE task_id=? ORDER BY step_seq ASC`, taskID)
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

// GetEvalRun returns the raw JSON report for one persisted run.
func (s *Store) GetEvalRun(runID string) (string, error) {
	var raw string
	err := s.db.QueryRow(`SELECT report_json FROM eval_runs WHERE run_id=?`, runID).Scan(&raw)
	return raw, err
}

// SaveEvalRun persists one evaluation report for baseline/optimized comparison.
func (s *Store) SaveEvalRun(runID, policy string, report any) error {
	b, err := json.Marshal(report)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(
		`INSERT OR REPLACE INTO eval_runs(run_id, policy, report_json, created_at) VALUES(?, ?, ?, ?)`,
		runID, policy, string(b), time.Now().UTC().Format(time.RFC3339Nano))
	return err
}
