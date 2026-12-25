package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/xingyuOrxiaoli/StarAgent/internal/clusterbus"
	"github.com/xingyuOrxiaoli/StarAgent/internal/store"
)

// LeaseRenewer extends a task's concurrency lease in Redis.
type LeaseRenewer interface {
	RenewLease(ctx context.Context, taskID string) (bool, error)
}

// ClusterHooks wires the shared PostgreSQL lease store and Redis event bus.
type ClusterHooks struct {
	ReplicaID   string
	LeaseTTL    time.Duration
	MaxAttempts int // 1 disables auto-takeover (phase-1 fail-fast LEASE_EXPIRED)
	Leases      store.LeaseStore
	Bus         *clusterbus.Bus
	Admission   LeaseRenewer
}

// StartCluster attaches cluster coordination and starts cancel broadcast
// subscription plus periodic lease renewal / expiry sweeping.
func (s *Server) StartCluster(hooks *ClusterHooks) {
	s.Cluster = hooks
	ctx, cancel := context.WithCancel(context.Background())
	s.clusterCancel = cancel
	if hooks.Bus != nil {
		go func() {
			_ = hooks.Bus.SubscribeCancel(ctx, func(taskID string) { s.cancelLocal(taskID) })
		}()
	}
	go func() {
		interval := hooks.LeaseTTL / 3
		if interval < time.Second {
			interval = time.Second
		}
		if interval > 10*time.Second {
			interval = 10 * time.Second
		}
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				s.renewClusterLeases(ctx)
			}
		}
	}()
}

func (s *Server) renewClusterLeases(ctx context.Context) {
	h := s.Cluster
	if h == nil || h.Leases == nil {
		return
	}
	_, _ = h.Leases.ExpireLeases(ctx, h.MaxAttempts)

	s.mu.Lock()
	ids := make([]string, 0, len(s.tasks))
	for id, rt := range s.tasks {
		rt.mu.Lock()
		done := rt.done
		rt.mu.Unlock()
		if !done {
			ids = append(ids, id)
		}
	}
	s.mu.Unlock()

	for _, id := range ids {
		if st, ok := h.Leases.(interface {
			State(context.Context, string) (string, string, error)
		}); ok {
			if _, owner, err := st.State(ctx, id); err == nil && owner != "" && owner != h.ReplicaID {
				s.cancelLocal(id)
				continue
			}
		}
		_ = h.Leases.RenewLease(ctx, id, h.ReplicaID, h.LeaseTTL)
		if h.Admission != nil {
			_, _ = h.Admission.RenewLease(ctx, id)
		}
	}
}

func (s *Server) cancelLocal(taskID string) {
	s.mu.Lock()
	rt, exists := s.tasks[taskID]
	s.mu.Unlock()
	if exists {
		rt.cancel()
	}
}

// eventsCluster streams SSE from Redis Streams so subscribers can land on any replica.
func (s *Server) eventsCluster(w http.ResponseWriter, r *http.Request, id string) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	if s.Store != nil {
		if _, err := s.Store.GetTask(id); err != nil {
			writeErr(w, http.StatusNotFound, "unknown task")
			return
		}
	}
	from := r.Header.Get("Last-Event-ID")
	if from == "" {
		from = r.URL.Query().Get("from")
	}
	if from == "" {
		from = "0-0"
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	flusher.Flush()

	for {
		events, err := s.Cluster.Bus.ReadEvents(r.Context(), id, from, 300*time.Millisecond)
		if err != nil {
			if errors.Is(err, redis.Nil) || r.Context().Err() != nil {
				return
			}
			s.logger().Warn("cluster_stream_read_error", map[string]any{"task_id": id, "error": err.Error()})
			return
		}
		for _, se := range events {
			b, _ := json.Marshal(se.Event)
			_, _ = fmt.Fprintf(w, "id: %s\nevent: %s\ndata: %s\n\n", se.ID, se.Event.Type, string(b))
			from = se.ID
			if se.Event.Type == "end" {
				return
			}
		}
		if len(events) > 0 {
			flusher.Flush()
		}
		if r.Context().Err() != nil {
			return
		}
	}
}

// cancelCluster marks the task cancelled in PostgreSQL and broadcasts to all replicas.
func (s *Server) cancelCluster(w http.ResponseWriter, r *http.Request, id string) {
	if s.Store != nil {
		if _, err := s.Store.GetTask(id); err != nil {
			writeErr(w, http.StatusNotFound, "unknown task")
			return
		}
	}
	ctx := context.Background()
	if err := s.Cluster.Leases.MarkCancelled(ctx, id); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if s.Cluster.Bus != nil {
		_ = s.Cluster.Bus.PublishCancel(ctx, id)
	}
	s.cancelLocal(id)
	writeJSON(w, http.StatusOK, map[string]string{"task_id": id, "status": "cancelled"})
}
