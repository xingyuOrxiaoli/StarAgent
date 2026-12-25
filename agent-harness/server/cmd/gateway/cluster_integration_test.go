//go:build integration

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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
	"github.com/xingyuOrxiaoli/StarAgent/internal/server"
)

type gwStubExec struct{ snap *contract.PageSnapshot }

func (e gwStubExec) Snapshot(ctx context.Context, taskID, sessionID string) (*contract.PageSnapshot, error) {
	return e.snap, nil
}
func (e gwStubExec) Act(ctx context.Context, a contract.Action, taskID, sessionID string) (*contract.PageSnapshot, error) {
	return e.snap, nil
}

type gwStubModel struct{}

func (m gwStubModel) Name() string  { return "stub" }
func (m gwStubModel) Route() string { return "remote" }
func (m gwStubModel) Chat(ctx context.Context, req model.Request) (model.Response, error) {
	time.Sleep(15 * time.Millisecond)
	return model.Response{
		Model: "stub", Route: "remote", TokensIn: 50, TokensOut: 20, CostCNY: 0.001,
		ToolCalls: []model.ToolCall{{ID: "c1", Name: "finish", Arguments: `{"result":"done"}`}},
	}, nil
}

// TestClusterWithRealRedisAndGateway exercises the real local Redis + PostgreSQL
// containers with three replicas behind the loopback gateway.
func TestClusterWithRealRedisAndGateway(t *testing.T) {
	dsn := os.Getenv("HARNESS_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("HARNESS_TEST_POSTGRES_DSN not set")
	}
	redisAddr := os.Getenv("HARNESS_TEST_REDIS_ADDR")
	if redisAddr == "" {
		redisAddr = "127.0.0.1:6379"
	}
	rdb := redis.NewClient(&redis.Options{Addr: redisAddr})
	if err := rdb.Ping(context.Background()).Err(); err != nil {
		t.Skipf("local redis unavailable: %v", err)
	}
	pg, err := pgstore.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pg.Close()
	const prefix = "gwitest"
	_ = rdb.Del(context.Background(), prefix+":rpm", prefix+":tpm", prefix+":inflight").Err()

	cfg := &config.Config{}
	cfg.Server.Addr = "127.0.0.1:8080"
	cfg.Budget = contract.DefaultBudget()
	cfg.RateLimit.RPM, cfg.RateLimit.TPM, cfg.RateLimit.MaxConcurrentTasks = 6000, 10000000, 8
	snap := executor.BuildSnapshot(executor.RawPage{URL: "https://example.test"}, "t", "s")
	exec := gwStubExec{snap: snap}
	leaseTTL := 30 * time.Second
	limiter := clusterlimit.New(rdb, cfg.RateLimit.RPM, cfg.RateLimit.TPM, cfg.RateLimit.MaxConcurrentTasks, leaseTTL, prefix)
	bus := clusterbus.New(rdb, prefix, 2000)

	var replicas []string
	for i := 1; i <= 3; i++ {
		ledger, err := clusterledger.New(pg.DB(), 200000, 5.0)
		if err != nil {
			t.Fatal(err)
		}
		router := model.NewRouter(gwStubModel{}, nil, "remote_only", ledger)
		srv := server.NewWithLedger(cfg, pg, router, exec, ledger, logx.New(io.Discard))
		srv.Limiter = limiter
		srv.StartCluster(&server.ClusterHooks{
			ReplicaID: fmt.Sprintf("replica-%d", i), LeaseTTL: leaseTTL,
			Leases: pg, Bus: bus, Admission: limiter,
		})
		ts := httptest.NewServer(srv.Handler())
		defer func() { ts.Close(); srv.Shutdown() }()
		replicas = append(replicas, strings.TrimPrefix(ts.URL, "http://"))
	}

	g := NewGateway(replicas, "")
	gw := httptest.NewServer(g.Handler())
	defer gw.Close()

	runPrefix := fmt.Sprintf("gw-%d-", time.Now().UnixNano())
	t.Cleanup(func() {
		_, _ = pg.DB().Exec(`DELETE FROM harness_tasks WHERE task_id LIKE $1`, runPrefix+"%")
		_, _ = pg.DB().Exec(`DELETE FROM harness_trace_steps WHERE task_id LIKE $1`, runPrefix+"%")
		_, _ = pg.DB().Exec(`DELETE FROM harness_task_budget WHERE task_id LIKE $1`, runPrefix+"%")
		_, _ = pg.DB().Exec(`DELETE FROM harness_ledger_charges WHERE task_id LIKE $1`, runPrefix+"%")
	})

	const total, workers = 64, 16
	var accepted, rejected, other atomic.Int64
	var acceptedIDs sync.Map
	var wg sync.WaitGroup
	sem := make(chan struct{}, workers)
	var maxInflight int64
	for i := 0; i < total; i++ {
		wg.Add(1)
		sem <- struct{}{}
		go func(n int) {
			defer wg.Done()
			defer func() { <-sem }()
			body := fmt.Sprintf(`{"task_id":"%s%d","session_id":"s%d","instruction":"集群压测"}`, runPrefix, n, n%5)
			resp, err := http.Post(gw.URL+"/tasks", "application/json", bytes.NewReader([]byte(body)))
			if err != nil {
				other.Add(1)
				return
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			switch resp.StatusCode {
			case http.StatusAccepted:
				accepted.Add(1)
				acceptedIDs.Store(fmt.Sprintf("%s%d", runPrefix, n), true)
			case http.StatusTooManyRequests:
				rejected.Add(1)
			default:
				other.Add(1)
			}
			if n := limiter.InFlight(); int64(n) > maxInflight {
				maxInflight = int64(n)
			}
		}(i)
	}
	wg.Wait()

	t.Logf("real cluster 3 replicas: accepted=%d rate_limited=%d max_inflight=%d", accepted.Load(), rejected.Load(), maxInflight)
	if other.Load() != 0 || accepted.Load()+rejected.Load() != total {
		t.Fatalf("unexpected responses: accepted=%d rejected=%d other=%d", accepted.Load(), rejected.Load(), other.Load())
	}
	if maxInflight > int64(cfg.RateLimit.MaxConcurrentTasks) {
		t.Fatalf("global concurrency exceeded: %d > %d", maxInflight, cfg.RateLimit.MaxConcurrentTasks)
	}
	if rejected.Load() == 0 {
		t.Fatal("expected 429 fast rejects under 64 concurrent submits with max_concurrent=8")
	}
	// Wait for all accepted tasks to settle and verify no duplicate step traces.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && limiter.InFlight() > 0 {
		time.Sleep(20 * time.Millisecond)
	}
	if limiter.InFlight() != 0 {
		t.Fatalf("concurrency leases leaked: %d", limiter.InFlight())
	}
	var stepCount int
	_ = pg.DB().QueryRow(`SELECT COUNT(*) FROM harness_trace_steps WHERE task_id LIKE $1`, runPrefix+"%").Scan(&stepCount)
	if int64(stepCount) != accepted.Load() {
		t.Fatalf("expected exactly 1 trace per accepted task: steps=%d accepted=%d", stepCount, accepted.Load())
	}

	// SSE through the gateway (any replica) serves the Redis Streams terminal event.
	var sseTaskID string
	acceptedIDs.Range(func(k, v any) bool { sseTaskID = k.(string); return false })
	if sseTaskID == "" {
		t.Fatal("no accepted task to check SSE")
	}
	req, _ := http.NewRequest(http.MethodGet, gw.URL+"/tasks/"+sseTaskID+"/events?from=0-0", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), "event: end") {
		t.Fatalf("expected SSE end via gateway, got %d %s", resp.StatusCode, string(raw))
	}
	var status struct {
		Upstreams map[string]bool `json:"upstreams"`
	}
	resp, err = http.Get(gw.URL + "/gateway/healthz")
	if err != nil {
		t.Fatal(err)
	}
	_ = json.NewDecoder(resp.Body).Decode(&status)
	resp.Body.Close()
	for addr, healthy := range status.Upstreams {
		if !healthy {
			t.Fatalf("upstream %s unhealthy", addr)
		}
	}
}
