package main

import (
	"context"
	"fmt"
	"io"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"sort"
	"sync/atomic"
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
	httpserver "github.com/xingyuOrxiaoli/StarAgent/internal/server"
)

// startClusterInProcess starts N replicas wired to the local Redis + PostgreSQL
// containers and exposes a round-robin loopback proxy so one load test exercises
// global admission, shared budget and replica-to-replica state consistency.
func startClusterInProcess(token string, rpm float64, tpm, maxConcurrent, replicas int, prefix string) (*httptest.Server, func(), error) {
	dsn := os.Getenv("HARNESS_POSTGRES_DSN")
	if dsn == "" {
		return nil, nil, fmt.Errorf("-cluster requires HARNESS_POSTGRES_DSN")
	}
	redisAddr := os.Getenv("HARNESS_REDIS_ADDR")
	if redisAddr == "" {
		redisAddr = "127.0.0.1:6379"
	}
	if !config.IsLoopbackAddr(redisAddr) {
		return nil, nil, fmt.Errorf("cluster redis addr must bind loopback only")
	}
	pg, err := pgstore.Open(dsn)
	if err != nil {
		return nil, nil, err
	}
	rdb := redis.NewClient(&redis.Options{Addr: redisAddr})
	if err := rdb.Ping(context.Background()).Err(); err != nil {
		_ = pg.Close()
		_ = rdb.Close()
		return nil, nil, err
	}
	if replicas < 2 {
		replicas = 2
	}

	leaseTTL := 30 * time.Second
	ledger, err := clusterledger.New(pg.DB(), 200000, 5.0)
	if err != nil {
		_ = pg.Close()
		_ = rdb.Close()
		return nil, nil, err
	}
	limiter := clusterlimit.New(rdb, rpm, tpm, maxConcurrent, leaseTTL, prefix)
	bus := clusterbus.New(rdb, prefix, 2000)
	snap := executor.BuildSnapshot(executor.RawPage{URL: "https://bench.test", VisibleText: "压测页面"}, "t", "s")
	router := model.NewRouter(benchModel{}, benchModel{}, "remote_only", ledger)

	var upstreams []*httptest.Server
	var servers []*httpserver.Server
	for i := 0; i < replicas; i++ {
		cfg := &config.Config{}
		cfg.Server.Addr = "127.0.0.1:0"
		cfg.Server.LocalToken = token
		cfg.Budget = contract.DefaultBudget()
		cfg.RateLimit.RPM, cfg.RateLimit.TPM, cfg.RateLimit.MaxConcurrentTasks = rpm, tpm, maxConcurrent
		cfg.Model.Policy = "remote_only"
		srv := httpserver.NewWithLedger(cfg, pg, router, benchExec{snap: snap}, ledger, logx.New(io.Discard))
		srv.Limiter = limiter
		srv.StartCluster(&httpserver.ClusterHooks{
			ReplicaID:   fmt.Sprintf("bench-%d", i),
			LeaseTTL:    leaseTTL,
			MaxAttempts: 3,
			Leases:      pg,
			Bus:         bus,
			Admission:   limiter,
		})
		servers = append(servers, srv)
		upstreams = append(upstreams, httptest.NewServer(srv.Handler()))
	}

	var rr atomic.Uint64
	proxy := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			target := upstreams[rr.Add(1)%uint64(len(upstreams))]
			u, _ := url.Parse(target.URL)
			pr.SetURL(u)
			pr.SetXForwarded()
		},
		FlushInterval: -1,
	}
	entry := httptest.NewServer(proxy)
	cleanup := func() {
		entry.Close()
		for _, s := range servers {
			s.Shutdown()
		}
		for _, u := range upstreams {
			u.Close()
		}
		_ = bus.Close()
		_ = rdb.Close()
		_, _ = pg.DB().Exec(`DELETE FROM harness_tasks WHERE task_id LIKE $1`, prefix+"%")
		_, _ = pg.DB().Exec(`DELETE FROM harness_trace_steps WHERE task_id LIKE $1`, prefix+"%")
		_, _ = pg.DB().Exec(`DELETE FROM harness_task_budget WHERE task_id LIKE $1`, prefix+"%")
		_, _ = pg.DB().Exec(`DELETE FROM harness_ledger_charges WHERE task_id LIKE $1`, prefix+"%")
		_, _ = pg.DB().Exec(`DELETE FROM harness_eval_runs WHERE run_id LIKE $1`, prefix+"%")
		keys, _ := rdb.Keys(context.Background(), prefix+":*").Result()
		sort.Strings(keys)
		if len(keys) > 0 {
			_ = rdb.Del(context.Background(), keys...).Err()
		}
		_ = pg.Close()
	}
	return entry, cleanup, nil
}
