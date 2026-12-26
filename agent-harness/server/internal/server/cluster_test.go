//go:build integration

package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/xingyuOrxiaoli/StarAgent/internal/clusterbus"
	"github.com/xingyuOrxiaoli/StarAgent/internal/clusterledger"
	"github.com/xingyuOrxiaoli/StarAgent/internal/clusterlimit"
	"github.com/xingyuOrxiaoli/StarAgent/internal/config"
	"github.com/xingyuOrxiaoli/StarAgent/internal/contract"
	"github.com/xingyuOrxiaoli/StarAgent/internal/executor"
	"github.com/xingyuOrxiaoli/StarAgent/internal/logx"
	"github.com/xingyuOrxiaoli/StarAgent/internal/model"
	"github.com/xingyuOrxiaoli/StarAgent/internal/pgstore"
)

func newClusterReplica(t *testing.T, cfg *config.Config, pg *pgstore.Store, rdb *redis.Client, exec executor.Executor, m model.Model, replicaID string) *Server {
	t.Helper()
	ledger, err := clusterledger.New(pg.DB(), 200000, 5.0)
	if err != nil {
		t.Fatal(err)
	}
	leaseTTL := 30 * time.Second
	limiter := clusterlimit.New(rdb, cfg.RateLimit.RPM, cfg.RateLimit.TPM, cfg.RateLimit.MaxConcurrentTasks, leaseTTL, "testcluster")
	bus := clusterbus.New(rdb, "testcluster", 2000)
	router := model.NewRouter(m, nil, "remote_only", ledger)
	s := NewWithLedger(cfg, pg, router, exec, ledger, logx.New(io.Discard))
	s.Limiter = limiter
	s.StartCluster(&ClusterHooks{
		ReplicaID: replicaID, LeaseTTL: leaseTTL, MaxAttempts: 3,
		Leases: pg, Bus: bus, Admission: limiter,
	})
	t.Cleanup(func() { s.Shutdown() })
	return s
}

func TestClusterGlobalLimitCancelAndSSE(t *testing.T) {
	dsn := os.Getenv("HARNESS_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("HARNESS_TEST_POSTGRES_DSN not set")
	}
	pg, err := pgstore.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pg.Close()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer rdb.Close()

	cfg := &config.Config{}
	cfg.Server.Addr = "127.0.0.1:8080"
	cfg.Server.LocalToken = "test-token"
	cfg.Budget = contract.DefaultBudget()
	cfg.RateLimit.RPM, cfg.RateLimit.TPM, cfg.RateLimit.MaxConcurrentTasks = 600, 600000, 1
	snap := executor.BuildSnapshot(executor.RawPage{URL: "https://example.test"}, "t1", "s1")
	exec := &stubExec{snap: snap}

	idHold := fmt.Sprintf("cluster-hold-%d", time.Now().UnixNano())
	idReject := fmt.Sprintf("cluster-reject-%d", time.Now().UnixNano())
	t.Cleanup(func() {
		_, _ = pg.DB().Exec(`DELETE FROM harness_tasks WHERE task_id IN ($1, $2)`, idHold, idReject)
		_, _ = pg.DB().Exec(`DELETE FROM harness_task_budget WHERE task_id IN ($1, $2)`, idHold, idReject)
		_, _ = pg.DB().Exec(`DELETE FROM harness_ledger_charges WHERE task_id IN ($1, $2)`, idHold, idReject)
	})

	s1 := newClusterReplica(t, cfg, pg, rdb, exec, &blockingModel{}, "replica-1")
	s2 := newClusterReplica(t, cfg, pg, rdb, exec, &blockingModel{}, "replica-2")
	ts1 := httptest.NewServer(s1.Handler())
	defer ts1.Close()
	ts2 := httptest.NewServer(s2.Handler())
	defer ts2.Close()

	resp := doAuth(t, http.MethodPost, ts1.URL+"/tasks", []byte(`{"task_id":"`+idHold+`","session_id":"s1","instruction":"占用全局并发槽"}`))
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("expected 202 on replica-1, got %d", resp.StatusCode)
	}
	resp.Body.Close()
	waitTaskStatus(t, ts1.URL, idHold, contract.TaskRunning)

	// Replica-2 must see replica-1's global concurrency lease and fast-reject with 429.
	resp = doAuth(t, http.MethodPost, ts2.URL+"/tasks", []byte(`{"task_id":"`+idReject+`","session_id":"s1","instruction":"跨副本拒绝"}`))
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	resp.Body.Close()
	if resp.StatusCode != http.StatusTooManyRequests || out["dimension"] != "concurrency" {
		t.Fatalf("expected global 429 concurrency, got %d %+v", resp.StatusCode, out)
	}

	// Cancel issued on replica-2 must reach replica-1 via Pub/Sub.
	resp = doAuth(t, http.MethodPost, ts2.URL+"/tasks/"+idHold+"/cancel", nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on cross-replica cancel, got %d", resp.StatusCode)
	}
	waitTaskStatus(t, ts1.URL, idHold, contract.TaskCancelled)

	// SSE from replica-2 reads the stream produced by replica-1 and closes on end.
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, ts2.URL+"/tasks/"+idHold+"/events?from=0-0", nil)
	req.Header.Set("Authorization", "Bearer test-token")
	evResp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(evResp.Body)
	evResp.Body.Close()
	if evResp.StatusCode != http.StatusOK || !strings.Contains(string(body), "event: end") {
		t.Fatalf("expected SSE end event from replica-2, got %d %s", evResp.StatusCode, string(body))
	}

	// Rejected task never entered the idempotency table; retry on replica-2 succeeds.
	s2.Router = model.NewRouter(&stubModel{}, nil, "remote_only", s2.Ledger)
	resp = doAuth(t, http.MethodPost, ts2.URL+"/tasks", []byte(`{"task_id":"`+idReject+`","session_id":"s1","instruction":"重试"}`))
	resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("expected retry to succeed after cancel, got %d", resp.StatusCode)
	}
	waitTaskStatus(t, ts2.URL, idReject, contract.TaskSucceeded)
}

type gatedModel struct{ release chan struct{} }

func (m *gatedModel) Name() string  { return "gated" }
func (m *gatedModel) Route() string { return "remote" }
func (m *gatedModel) Chat(ctx context.Context, req model.Request) (model.Response, error) {
	select {
	case <-m.release:
	case <-ctx.Done():
		return model.Response{}, ctx.Err()
	}
	s := &stubModel{}
	return s.Chat(ctx, req)
}

type affinityExec struct{ stubExec }

func (e *affinityExec) BindSession(ctx context.Context, sessionID, startURL string) (bool, error) {
	return true, nil // simulate ClusterAffinity=true on a new owner replica
}
func (e *affinityExec) ReleaseSession(sessionID string)    {}
func (e *affinityExec) SessionBound(sessionID string) bool { return true }

func TestClusterLeaseAutoTakeoverAndSessionRebind(t *testing.T) {
	dsn := os.Getenv("HARNESS_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("HARNESS_TEST_POSTGRES_DSN not set")
	}
	pg, err := pgstore.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pg.Close()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer rdb.Close()

	cfg := &config.Config{}
	cfg.Server.Addr = "127.0.0.1:8080"
	cfg.Server.LocalToken = "test-token"
	cfg.Budget = contract.DefaultBudget()
	cfg.RateLimit.RPM, cfg.RateLimit.TPM, cfg.RateLimit.MaxConcurrentTasks = 600, 600000, 2

	id := fmt.Sprintf("cluster-takeover-%d", time.Now().UnixNano())
	t.Cleanup(func() {
		_, _ = pg.DB().Exec(`DELETE FROM harness_tasks WHERE task_id=$1`, id)
		_, _ = pg.DB().Exec(`DELETE FROM harness_trace_steps WHERE task_id=$1`, id)
		_, _ = pg.DB().Exec(`DELETE FROM harness_task_budget WHERE task_id=$1`, id)
		_, _ = pg.DB().Exec(`DELETE FROM harness_ledger_charges WHERE task_id=$1`, id)
	})

	snap := executor.BuildSnapshot(executor.RawPage{URL: "https://example.test"}, id, "s1")
	gate := &gatedModel{release: make(chan struct{})}
	s1 := newClusterReplica(t, cfg, pg, rdb, &stubExec{snap: snap}, gate, "replica-1")
	s2 := newClusterReplica(t, cfg, pg, rdb, &affinityExec{stubExec{snap: snap}}, &stubModel{}, "replica-2")
	ts1 := httptest.NewServer(s1.Handler())
	defer ts1.Close()
	ts2 := httptest.NewServer(s2.Handler())
	defer ts2.Close()

	body := []byte(`{"task_id":"` + id + `","session_id":"s1","instruction":"租约自动接管"}`)
	resp := doAuth(t, http.MethodPost, ts1.URL+"/tasks", body)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("expected 202 on replica-1, got %d", resp.StatusCode)
	}
	resp.Body.Close()
	waitTaskStatus(t, ts1.URL, id, contract.TaskRunning)

	// Force lease expiry to simulate a crashed owner without waiting for TTL.
	if _, err := pg.DB().Exec(`UPDATE harness_tasks SET lease_until=NOW() - INTERVAL '1 second' WHERE task_id=$1`, id); err != nil {
		t.Fatal(err)
	}
	// Simulate a trace step persisted by the crashed owner before takeover.
	if err := pg.AppendStep(contract.StepTrace{TaskID: id, StepSeq: 1, Phase: "plan", Decision: "before-crash"}); err != nil {
		t.Fatal(err)
	}
	// Idempotent retry lands on replica-2 and wins the expired lease.
	resp = doAuth(t, http.MethodPost, ts2.URL+"/tasks", body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("expected takeover 202 on replica-2, got %d", resp.StatusCode)
	}
	waitTaskStatus(t, ts2.URL, id, contract.TaskSucceeded)

	var status, owner string
	var attempt int
	if err := pg.DB().QueryRow(`SELECT status, owner_replica, attempt FROM harness_tasks WHERE task_id=$1`, id).Scan(&status, &owner, &attempt); err != nil {
		t.Fatal(err)
	}
	if status != contract.TaskSucceeded || owner != "replica-2" || attempt != 2 {
		t.Fatalf("unexpected takeover state: status=%s owner=%s attempt=%d", status, owner, attempt)
	}
	steps, err := pg.Steps(id)
	if err != nil || len(steps) != 2 || steps[1].StepSeq != 2 {
		t.Fatalf("takeover must keep step_seq monotonic and append-only: steps=%+v err=%v", steps, err)
	}

	// SSE read from replica-2 must include SESSION_REBOUND and a terminal end event.
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, ts2.URL+"/tasks/"+id+"/events?from=0-0", nil)
	req.Header.Set("Authorization", "Bearer test-token")
	evResp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	eventBody, _ := io.ReadAll(evResp.Body)
	evResp.Body.Close()
	if !strings.Contains(string(eventBody), "event: SESSION_REBOUND") || !strings.Contains(string(eventBody), "event: end") {
		t.Fatalf("expected SESSION_REBOUND and end events, got %s", string(eventBody))
	}

	// Release the superseded owner: it must detect lease loss without overwriting
	// persisted status or closing the Redis Stream.
	close(gate.release)
	time.Sleep(300 * time.Millisecond)
	if err := pg.DB().QueryRow(`SELECT status, owner_replica FROM harness_tasks WHERE task_id=$1`, id).Scan(&status, &owner); err != nil {
		t.Fatal(err)
	}
	if status != contract.TaskSucceeded || owner != "replica-2" {
		t.Fatalf("old owner overwrote new owner state: status=%s owner=%s", status, owner)
	}
}
