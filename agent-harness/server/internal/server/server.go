// Package server exposes the AgentHarness runtime over local HTTP + SSE.
// Only loopback binding is permitted; cancellation is explicit via POST /tasks/{id}/cancel.
package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/xingyuOrxiaoli/StarAgent/internal/agent"
	"github.com/xingyuOrxiaoli/StarAgent/internal/budget"
	"github.com/xingyuOrxiaoli/StarAgent/internal/config"
	"github.com/xingyuOrxiaoli/StarAgent/internal/contract"
	"github.com/xingyuOrxiaoli/StarAgent/internal/executor"
	"github.com/xingyuOrxiaoli/StarAgent/internal/logx"
	"github.com/xingyuOrxiaoli/StarAgent/internal/model"
	"github.com/xingyuOrxiaoli/StarAgent/internal/ratelimit"
	"github.com/xingyuOrxiaoli/StarAgent/internal/store"
)

// taskRetention bounds how long finished tasks keep their in-memory SSE buffer.
// After this window the task remains queryable via SQLite /trace and /tasks/{id}.
const (
	taskRetention        = 10 * time.Minute
	maxEventsPerTask     = 2000
	maxEventBytesPerTask = 4 << 20
)

type runningTask struct {
	cancel      context.CancelFunc
	mu          sync.Mutex
	events      []agent.Event
	bytes       int
	overflow    bool
	done        bool
	subscribers int
	finishedAt  time.Time
}

// Server wires config, budgets, limiters, store and the Agent Loop.
type Server struct {
	Cfg     *config.Config
	Ledger  budget.LedgerStore
	Limiter ratelimit.Admission
	Store   store.TaskStore
	Router  *model.Router
	Exec    executor.Executor

	mu            sync.Mutex
	tasks         map[string]*runningTask
	stats         runtimeStats
	Log           *logx.Logger
	startedAt     time.Time
	Cluster       *ClusterHooks
	clusterCancel context.CancelFunc
}

func (s *Server) logger() *logx.Logger {
	if s.Log == nil {
		return logx.New(nil)
	}
	return s.Log
}

// New constructs the HTTP server with a self-contained ledger and logger.
func New(cfg *config.Config, st store.TaskStore, router *model.Router, exec executor.Executor) *Server {
	return NewWithLedger(cfg, st, router, exec, nil, nil)
}

// NewWithLedger wires an externally shared ledger and structured logger so the
// model router and HTTP accounting always reference the same budget instance.
func NewWithLedger(cfg *config.Config, st store.TaskStore, router *model.Router, exec executor.Executor, ledger budget.LedgerStore, log *logx.Logger) *Server {
	if ledger == nil {
		ledger = budget.NewLedger(200000, 5.0)
	}
	if log == nil {
		log = logx.New(io.Discard)
	}
	return &Server{
		Cfg:       cfg,
		Ledger:    ledger,
		Limiter:   ratelimit.New(cfg.RateLimit.RPM, cfg.RateLimit.TPM, cfg.RateLimit.MaxConcurrentTasks),
		Store:     st,
		Router:    router,
		Exec:      exec,
		tasks:     map[string]*runningTask{},
		Log:       log,
		startedAt: time.Now(),
	}
}

// Shutdown cancels all running tasks so graceful HTTP shutdown is bounded.
func (s *Server) Shutdown() {
	if s.clusterCancel != nil {
		s.clusterCancel()
	}
	s.mu.Lock()
	tasks := make([]*runningTask, 0, len(s.tasks))
	for _, rt := range s.tasks {
		tasks = append(tasks, rt)
	}
	s.mu.Unlock()
	for _, rt := range tasks {
		rt.cancel()
	}
	s.logger().Info("server_shutdown", map[string]any{"running_tasks": len(tasks)})
}

// Handler returns the HTTP mux with all local endpoints.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.withAuth(s.healthz))
	mux.HandleFunc("GET /metrics", s.withAuth(s.metrics))
	mux.HandleFunc("POST /tasks", s.withAuth(s.createTask))
	mux.HandleFunc("GET /tasks", s.withAuth(s.listTasks))
	mux.HandleFunc("GET /tasks/{id}", s.withAuth(s.getTask))
	mux.HandleFunc("GET /tasks/{id}/events", s.withAuth(s.events))
	mux.HandleFunc("GET /tasks/{id}/trace", s.withAuth(s.trace))
	mux.HandleFunc("GET /tasks/{id}/usage", s.withAuth(s.usage))
	mux.HandleFunc("POST /tasks/{id}/cancel", s.withAuth(s.cancel))
	return s.withRequestID(s.withAccessLog(mux))
}

func (s *Server) withAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.Cfg.Server.LocalToken != "" {
			got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			if got == "" {
				// EventSource cannot set custom headers; query token is accepted on loopback only.
				got = r.URL.Query().Get("token")
			}
			if !s.tokenMatches(got) {
				writeErr(w, http.StatusUnauthorized, "invalid local token")
				return
			}
		}
		next(w, r)
	}
}

// emit appends one SSE event with a hard per-task memory bound.
// On overflow the task is cancelled and flagged so the terminal state is failed.
func (s *Server) emit(rt *runningTask, taskID string, e agent.Event) {
	if s.Cluster != nil && s.Cluster.Bus != nil {
		_, _ = s.Cluster.Bus.AppendEvent(context.Background(), taskID, e)
		return
	}
	rt.mu.Lock()
	b, _ := json.Marshal(e)
	if len(rt.events) < maxEventsPerTask && rt.bytes+len(b) <= maxEventBytesPerTask {
		rt.events = append(rt.events, e)
		rt.bytes += len(b)
		rt.mu.Unlock()
		return
	}
	overflow := !rt.overflow
	if overflow {
		rt.overflow = true
	}
	rt.mu.Unlock()
	if overflow {
		rt.cancel()
		s.logger().Warn("sse_buffer_overflow", map[string]any{"task_id": taskID})
	}
}

// sweepTasks evicts finished SSE buffers past their retention window.
func (s *Server) sweepTasks() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, rt := range s.tasks {
		rt.mu.Lock()
		expired := rt.done && !rt.finishedAt.IsZero() && time.Since(rt.finishedAt) > taskRetention
		rt.mu.Unlock()
		if expired {
			delete(s.tasks, id)
		}
	}
}

func (s *Server) healthz(w http.ResponseWriter, r *http.Request) {
	resp := map[string]any{
		"status":     "ok",
		"service":    "AgentHarness",
		"policy":     s.Cfg.Model.Policy,
		"uptime_sec": int64(time.Since(s.startedAt).Seconds()),
	}
	if r.URL.Query().Get("probe") == "ready" {
		if s.Store == nil {
			writeErr(w, http.StatusServiceUnavailable, "store not configured")
			return
		}
		if err := s.Store.Ping(); err != nil {
			writeErr(w, http.StatusServiceUnavailable, "store unavailable: "+err.Error())
			return
		}
		if s.Cluster != nil && s.Cluster.Bus != nil {
			if err := s.Cluster.Bus.Ping(r.Context()); err != nil {
				writeErr(w, http.StatusServiceUnavailable, "redis unavailable: "+err.Error())
				return
			}
		}
		resp["ready"] = true
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) createTask(w http.ResponseWriter, r *http.Request) {
	s.sweepTasks()
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	var req contract.TaskRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request: "+err.Error())
		return
	}
	if req.TaskID == "" {
		req.TaskID = fmt.Sprintf("t-%d", time.Now().UnixNano())
	}
	if !validateTaskID(req.TaskID) {
		writeErr(w, http.StatusBadRequest, "invalid task_id: expected 1-64 chars of [A-Za-z0-9._-]")
		return
	}
	if !validateInstruction(req.Instruction) {
		writeErr(w, http.StatusBadRequest, "instruction must be 1-4000 characters")
		return
	}
	if !validateStartURL(req.StartURL) {
		writeErr(w, http.StatusBadRequest, "start_url must be http(s) with a host")
		return
	}
	if req.SessionID == "" {
		req.SessionID = "default"
	}
	if !validateSessionID(req.SessionID) {
		writeErr(w, http.StatusBadRequest, "invalid session_id: expected 1-64 chars of [A-Za-z0-9._-]")
		return
	}
	if req.Budget.MaxSteps <= 0 {
		req.Budget = s.Cfg.Budget
	} else {
		// Never allow a client to escalate beyond the local policy ceilings.
		if s.Cfg.Budget.MaxSteps > 0 && req.Budget.MaxSteps > s.Cfg.Budget.MaxSteps {
			req.Budget.MaxSteps = s.Cfg.Budget.MaxSteps
		}
		if s.Cfg.Budget.MaxTokens > 0 && req.Budget.MaxTokens > s.Cfg.Budget.MaxTokens {
			req.Budget.MaxTokens = s.Cfg.Budget.MaxTokens
		}
		if s.Cfg.Budget.MaxWallClockSec > 0 && req.Budget.MaxWallClockSec > s.Cfg.Budget.MaxWallClockSec {
			req.Budget.MaxWallClockSec = s.Cfg.Budget.MaxWallClockSec
		}
		if s.Cfg.Budget.MaxCostCNY > 0 && req.Budget.MaxCostCNY > s.Cfg.Budget.MaxCostCNY {
			req.Budget.MaxCostCNY = s.Cfg.Budget.MaxCostCNY
		}
	}
	if req.CreatedAt.IsZero() {
		req.CreatedAt = time.Now().UTC()
	}

	s.mu.Lock()
	rt, exists := s.tasks[req.TaskID]
	s.mu.Unlock()
	if exists {
		rt.mu.Lock()
		done := rt.done
		rt.mu.Unlock()
		if !done {
			writeJSON(w, http.StatusOK, map[string]string{"task_id": req.TaskID, "status": "already_running"})
			return
		}
		if s.Store != nil {
			if rec, err := s.Store.GetTask(req.TaskID); err == nil {
				writeJSON(w, http.StatusOK, map[string]string{
					"task_id": req.TaskID, "status": rec.Status, "result": rec.Result, "idempotent": "true",
				})
				return
			}
		}
	}

	// Fast-fail admission before any state mutation: a rejected task never enters
	// SQLite or the idempotency table, so clients can retry the same task_id safely.
	release, admitErr := s.Limiter.PreAdmit(context.Background(), req.TaskID, 1000)
	if admitErr != nil {
		var rle *ratelimit.RateLimitError
		if errors.As(admitErr, &rle) {
			s.stats.rate_limited.Add(1)
			writeRateLimitErr(w, rle)
			return
		}
		writeErr(w, http.StatusServiceUnavailable, admitErr.Error())
		return
	}

	// Idempotency across SSE buffer eviction and server restarts: never re-run a
	// persisted task unless its cluster lease expired and this replica wins takeover.
	if s.Store != nil {
		rec, err := s.Store.GetTask(req.TaskID)
		switch {
		case err == nil:
			if s.Cluster != nil && (rec.Status == contract.TaskRunning || rec.Status == contract.TaskCreated) {
				acquired, aerr := s.Cluster.Leases.TryAcquireLease(
					context.Background(), req.TaskID, s.Cluster.ReplicaID, s.Cluster.LeaseTTL)
				if aerr != nil {
					release()
					writeErr(w, http.StatusInternalServerError, aerr.Error())
					return
				}
				if !acquired {
					release()
					writeJSON(w, http.StatusOK, map[string]string{"task_id": req.TaskID, "status": "already_running"})
					return
				}
				// Takeover succeeded: resume from persisted trace with a fresh SSE stream append.
			} else {
				release()
				writeJSON(w, http.StatusOK, map[string]string{
					"task_id": req.TaskID, "status": rec.Status, "result": rec.Result, "idempotent": "true",
				})
				return
			}
		case errors.Is(err, sql.ErrNoRows):
			if err := s.Store.CreateTask(req); err != nil {
				release()
				writeErr(w, http.StatusInternalServerError, err.Error())
				return
			}
			if s.Cluster != nil {
				// Only one replica may win the owner lease; loser releases its admission slot.
				acquired, err := s.Cluster.Leases.TryAcquireLease(
					context.Background(), req.TaskID, s.Cluster.ReplicaID, s.Cluster.LeaseTTL)
				if err != nil {
					release()
					writeErr(w, http.StatusInternalServerError, err.Error())
					return
				}
				if !acquired {
					release()
					writeJSON(w, http.StatusOK, map[string]string{"task_id": req.TaskID, "status": "already_running"})
					return
				}
			} else {
				_ = s.Store.UpdateTaskStatus(req.TaskID, contract.TaskRunning, "")
			}
		default:
			release()
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	rt = &runningTask{cancel: cancel}
	s.mu.Lock()
	// Re-check under lock so two concurrent submits cannot start the same task twice.
	if _, exists = s.tasks[req.TaskID]; exists {
		s.mu.Unlock()
		release()
		cancel()
		writeJSON(w, http.StatusOK, map[string]string{"task_id": req.TaskID, "status": "already_running"})
		return
	}
	s.tasks[req.TaskID] = rt
	s.mu.Unlock()

	loop := &agent.Loop{
		Router:   s.Router,
		Exec:     s.Exec,
		Ledger:   s.Ledger,
		Limiter:  s.Limiter,
		Store:    s.Store,
		Admitted: true,
		Emit:     func(e agent.Event) { s.emit(rt, req.TaskID, e) },
	}
	if s.Cluster != nil {
		loop.Owner = s.Cluster.ReplicaID
		if st, ok := s.Store.(interface {
			State(context.Context, string) (string, string, error)
		}); ok {
			loop.StateCheck = func(id string) (string, string, error) {
				return st.State(context.Background(), id)
			}
		}
	}
	go func() {
		defer release()
		defer cancel()
		_, runErr := loop.Run(ctx, req)
		leaseLost := errors.Is(runErr, agent.ErrLeaseLost)
		rt.mu.Lock()
		rt.done = true
		rt.finishedAt = time.Now()
		overflow := rt.overflow
		rt.mu.Unlock()
		// A superseded owner must not close the Redis Stream still serving the new owner.
		if s.Cluster != nil && s.Cluster.Bus != nil && !leaseLost {
			_ = s.Cluster.Bus.Finish(context.Background(), req.TaskID)
		}
		switch {
		case leaseLost:
			s.logger().Info("lease_lost", map[string]any{"task_id": req.TaskID, "replica_id": s.Cluster.ReplicaID})
		case overflow:
			s.stats.failed.Add(1)
			if s.Store != nil {
				_ = s.Store.UpdateTaskStatus(req.TaskID, contract.TaskFailed, "SSE buffer overflow")
			}
		case errors.Is(runErr, agent.ErrWallClock):
			s.stats.failed.Add(1)
			if s.Store != nil {
				_ = s.Store.UpdateTaskStatus(req.TaskID, contract.TaskFailed, agent.ErrWallClock.Error())
			}
		case ctx.Err() != nil:
			s.stats.cancelled.Add(1)
			if s.Store != nil {
				_ = s.Store.UpdateTaskStatus(req.TaskID, contract.TaskCancelled, "cancelled by user")
			}
		case errors.Is(runErr, agent.ErrCancelled):
			s.stats.cancelled.Add(1)
		case runErr != nil:
			s.stats.failed.Add(1)
		default:
			s.stats.succeeded.Add(1)
		}
	}()

	s.stats.submitted.Add(1)
	writeJSON(w, http.StatusAccepted, map[string]string{"task_id": req.TaskID, "status": "accepted"})
}

// events streams SSE with Last-Event-ID resume support.
// Disconnecting one subscriber never cancels the task; use POST /tasks/{id}/cancel for that.
func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	s.sweepTasks()
	if s.Cluster != nil && s.Cluster.Bus != nil {
		s.eventsCluster(w, r, r.PathValue("id"))
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	id := r.PathValue("id")
	s.mu.Lock()
	rt, exists := s.tasks[id]
	s.mu.Unlock()
	if !exists {
		if s.Store != nil {
			if _, err := s.Store.GetTask(id); err == nil {
				writeErr(w, http.StatusGone, "SSE buffer expired, use /tasks/{id}/trace for replay")
				return
			}
		}
		writeErr(w, http.StatusNotFound, "unknown task")
		return
	}

	from := 0
	if last := r.Header.Get("Last-Event-ID"); last != "" {
		_, _ = fmt.Sscanf(last, "%d", &from)
	} else if q := r.URL.Query().Get("from"); q != "" {
		_, _ = fmt.Sscanf(q, "%d", &from)
	}

	rt.mu.Lock()
	rt.subscribers++
	rt.mu.Unlock()
	defer func() {
		rt.mu.Lock()
		rt.subscribers--
		rt.mu.Unlock()
	}()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	flusher.Flush() // send headers immediately so clients do not wait for the first event

	next := from
	ticker := time.NewTicker(300 * time.Millisecond)
	defer ticker.Stop()
	for {
		rt.mu.Lock()
		var batch []agent.Event
		for i := next; i < len(rt.events); i++ {
			batch = append(batch, rt.events[i])
		}
		done := rt.done
		rt.mu.Unlock()
		for _, e := range batch {
			b, _ := json.Marshal(e)
			_, _ = fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", next+1, e.Type, string(b))
			next++
		}
		if len(batch) > 0 {
			flusher.Flush()
		}
		if done && next >= len(rt.events) {
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *Server) listTasks(w http.ResponseWriter, r *http.Request) {
	if s.Store == nil {
		writeJSON(w, http.StatusOK, map[string]any{"tasks": []any{}})
		return
	}
	limit := 20
	if q := r.URL.Query().Get("limit"); q != "" {
		if n, err := strconv.Atoi(q); err == nil && n > 0 {
			limit = n
		}
	}
	tasks, err := s.Store.ListTasks(limit)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.mu.Lock()
	for i := range tasks {
		if rt, ok := s.tasks[tasks[i].TaskID]; ok {
			rt.mu.Lock()
			if !rt.done {
				tasks[i].Status = contract.TaskRunning
			}
			rt.mu.Unlock()
		}
	}
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"tasks": tasks})
}

func (s *Server) getTask(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	s.mu.Lock()
	rt, exists := s.tasks[id]
	s.mu.Unlock()
	if s.Store == nil {
		if exists {
			writeJSON(w, http.StatusOK, map[string]string{"task_id": id, "status": contract.TaskRunning})
			return
		}
		writeErr(w, http.StatusNotFound, "unknown task")
		return
	}
	rec, err := s.Store.GetTask(id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) && exists {
			writeJSON(w, http.StatusOK, map[string]string{"task_id": id, "status": contract.TaskRunning})
			return
		}
		writeErr(w, http.StatusNotFound, "unknown task")
		return
	}
	if exists {
		rt.mu.Lock()
		if !rt.done {
			rec.Status = contract.TaskRunning
		}
		rt.mu.Unlock()
	}
	writeJSON(w, http.StatusOK, rec)
}

func (s *Server) trace(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if s.Store == nil {
		writeErr(w, http.StatusServiceUnavailable, "store unavailable")
		return
	}
	steps, err := s.Store.Steps(id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"task_id": id, "steps": steps})
}

// usage exposes budget ceilings, settled usage and remaining headroom for one task.
func (s *Server) usage(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	charge, budgetSpec, ok := s.Ledger.Snapshot(id)
	if !ok {
		writeErr(w, http.StatusNotFound, "unknown task usage")
		return
	}
	remaining := map[string]any{
		"max_steps":          budgetSpec.MaxSteps - charge.Steps,
		"max_tokens":         budgetSpec.MaxTokens - charge.TokensUsed,
		"max_cost_cny":       budgetSpec.MaxCostCNY - charge.CostCNY,
		"max_wall_clock_sec": budgetSpec.MaxWallClockSec - int(charge.WallClockMS/1000),
	}
	var steps []contract.StepTrace
	if s.Store != nil {
		steps, _ = s.Store.Steps(id)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"task_id":    id,
		"used":       charge,
		"budget":     budgetSpec,
		"remaining":  remaining,
		"step_usage": steps,
	})
}

func (s *Server) cancel(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if s.Cluster != nil {
		s.cancelCluster(w, r, id)
		return
	}
	s.mu.Lock()
	rt, exists := s.tasks[id]
	s.mu.Unlock()
	if !exists {
		writeErr(w, http.StatusNotFound, "unknown task")
		return
	}
	rt.cancel()
	writeJSON(w, http.StatusOK, map[string]string{"task_id": id, "status": "cancelled"})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func errorCode(status int) string {
	switch status {
	case http.StatusBadRequest:
		return "BAD_REQUEST"
	case http.StatusUnauthorized:
		return "UNAUTHORIZED"
	case http.StatusNotFound:
		return "NOT_FOUND"
	case http.StatusGone:
		return "SSE_BUFFER_EXPIRED"
	case http.StatusTooManyRequests:
		return "RATE_LIMITED"
	case http.StatusServiceUnavailable:
		return "SERVICE_UNAVAILABLE"
	default:
		return "INTERNAL_ERROR"
	}
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{
		"error":      msg,
		"code":       errorCode(status),
		"request_id": w.Header().Get("X-Request-ID"),
	})
}

// writeRateLimitErr returns 429 with Retry-After and the throttled dimension so
// clients can apply backoff instead of polling a task that was never created.
func writeRateLimitErr(w http.ResponseWriter, e *ratelimit.RateLimitError) {
	sec := int(math.Ceil(e.RetryAfter.Seconds()))
	if sec < 1 {
		sec = 1
	}
	w.Header().Set("Retry-After", strconv.Itoa(sec))
	writeJSON(w, http.StatusTooManyRequests, map[string]any{
		"error":           e.Message,
		"code":            "RATE_LIMITED",
		"dimension":       e.Dimension,
		"retry_after_sec": sec,
		"request_id":      w.Header().Get("X-Request-ID"),
	})
}
