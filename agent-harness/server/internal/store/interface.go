package store

import (
	"context"
	"time"

	"github.com/xingyuOrxiaoli/StarAgent/internal/contract"
)

// TaskStore is the persistence contract shared by SQLite (single-node) and
// PostgreSQL (cluster) backends. (task_id, step_seq) is the idempotency key.
type TaskStore interface {
	CreateTask(contract.TaskRequest) error
	GetTask(string) (*contract.TaskRecord, error)
	ListTasks(limit int) ([]contract.TaskRecord, error)
	UpdateTaskStatus(taskID, status, result string) error
	AppendStep(contract.StepTrace) error
	Steps(taskID string) ([]contract.StepTrace, error)
	GetEvalRun(runID string) (string, error)
	SaveEvalRun(runID, policy string, report any) error
	Ping() error
	Close() error
}

// LeaseStore coordinates task ownership across replicas. Only the replica
// holding an unexpired lease may execute a task's Agent Loop.
type LeaseStore interface {
	TryAcquireLease(ctx context.Context, taskID, replicaID string, ttl time.Duration) (bool, error)
	RenewLease(ctx context.Context, taskID, replicaID string, ttl time.Duration) error
	MarkCancelled(ctx context.Context, taskID string) error
	Status(ctx context.Context, taskID string) (string, error)
	State(ctx context.Context, taskID string) (status, owner string, err error)
	ExpireLeases(ctx context.Context, maxAttempts int) (int64, error)
}

var _ TaskStore = (*Store)(nil)
