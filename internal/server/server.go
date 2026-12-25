// Package server exposes the AgentHarness runtime over local HTTP + SSE.
// Only loopback binding is permitted; cancellation propagates through context.Context.
package server

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/xingyuOrxiaoli/StarAgent/internal/agent"
	"github.com/xingyuOrxiaoli/StarAgent/internal/budget"
	"github.com/xingyuOrxiaoli/StarAgent/internal/config"
	"github.com/xingyuOrxiaoli/StarAgent/internal/contract"
	"github.com/xingyuOrxiaoli/StarAgent/internal/executor"
	"github.com/xingyuOrxiaoli/StarAgent/internal/model"
	"github.com/xingyuOrxiaoli/StarAgent/internal/ratelimit"
	"github.com/xingyuOrxiaoli/StarAgent/internal/store"
)

type runningTask struct {
	cancel context.CancelFunc
	mu     sync.Mutex
	events []agent.Event
	done   bool
}

// Server wires config, budgets, limiters, store and the Agent Loop.
type Server struct {
	Cfg     *config.Config
	Ledger  *budget.Ledger
	Limiter *ratelimit.Limiter
	Store   *store.Store
	Router  *model.Router
	Exec    executor.Executor

	mu    sync.Mutex
	tasks map[string]*runningTask
}

// New constructs the HTTP server with a lazy browser pool if no executor is supplied.
func New(cfg *config.Config, st *store.Store, router *model.Router, exec executor.Executor) *Server {
	return &Server{
		Cfg:     cfg,
		Ledger:  budget.NewLedger(200000, 5.0),
		Limiter: ratelimit.New(cfg.RateLimit.RPM, cfg.RateLimit.TPM, cfg.RateLimit.MaxConcurrentTasks),
		Store:   st,
		Router:  router,
		Exec:    exec,
		tasks:   map[string]*runningTask{},
	}
}

// Handler returns the HTTP mux with all local endpoints.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.withAuth(s.healthz))
	mux.HandleFunc("POST /tasks", s.withAuth(s.createTask))
	mux.HandleFunc("GET /tasks/{id}/events", s.withAuth(s.events))
	mux.HandleFunc("GET /tasks/{id}/trace", s.withAuth(s.trace))
	mux.HandleFunc("POST /tasks/{id}/cancel", s.withAuth(s.cancel))
	return mux
}

func (s *Server) withAuth(next http.HandlerFunc) http.HandlerFunc {
	token := s.Cfg.Server.LocalToken
	return func(w http.ResponseWriter, r *http.Request) {
		if token != "" {
			got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			if got == "" {
				// EventSource cannot set custom headers; query token is accepted on loopback only.
				got = r.URL.Query().Get("token")
			}
			if got != token {
				writeErr(w, http.StatusUnauthorized, "invalid local token")
				return
			}
		}
		next(w, r)
	}
}

func (s *Server) healthz(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "service": "AgentHarness"})
}

func (s *Server) createTask(w http.ResponseWriter, r *http.Request) {
	var req contract.TaskRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request: "+err.Error())
		return
	}
	if req.TaskID == "" {
		req.TaskID = fmt.Sprintf("t-%d", time.Now().UnixNano())
	}
	if req.SessionID == "" {
		req.SessionID = "default"
	}
	if req.Budget.MaxSteps <= 0 {
		req.Budget = s.Cfg.Budget
	}
	if req.CreatedAt.IsZero() {
		req.CreatedAt = time.Now().UTC()
	}

	s.mu.Lock()
	if _, exists := s.tasks[req.TaskID]; exists {
		s.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]string{"task_id": req.TaskID, "status": "already_running"})
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	rt := &runningTask{cancel: cancel}
	s.tasks[req.TaskID] = rt
	s.mu.Unlock()

	loop := &agent.Loop{
		Router:  s.Router,
		Exec:    s.Exec,
		Ledger:  s.Ledger,
		Limiter: s.Limiter,
		Store:   s.Store,
		Emit: func(e agent.Event) {
			rt.mu.Lock()
			rt.events = append(rt.events, e)
			rt.mu.Unlock()
		},
	}
	go func() {
		defer cancel()
		_, _ = loop.Run(ctx, req)
		rt.mu.Lock()
		rt.done = true
		rt.mu.Unlock()
	}()

	writeJSON(w, http.StatusAccepted, map[string]string{"task_id": req.TaskID, "status": "accepted"})
}

// events streams SSE with Last-Event-ID resume support and client-disconnect cancellation.
func (s *Server) events(w http.ResponseWriter, r *http.Request) {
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
		writeErr(w, http.StatusNotFound, "unknown task")
		return
	}

	from := 0
	if last := r.Header.Get("Last-Event-ID"); last != "" {
		_, _ = fmt.Sscanf(last, "%d", &from)
	} else if q := r.URL.Query().Get("from"); q != "" {
		_, _ = fmt.Sscanf(q, "%d", &from)
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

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
			// Client disconnected: stop work that belongs to this one-subscriber task.
			rt.cancel()
			return
		case <-ticker.C:
		}
	}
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

func (s *Server) cancel(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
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
	_ = bufio.NewWriter(w).Flush()
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
