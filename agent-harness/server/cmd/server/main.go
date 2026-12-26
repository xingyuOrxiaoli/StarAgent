// Package main is the entry point of AgentHarness.
package main

import (
	"context"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/xingyuOrxiaoli/StarAgent/internal/budget"
	"github.com/xingyuOrxiaoli/StarAgent/internal/clusterbus"
	"github.com/xingyuOrxiaoli/StarAgent/internal/clusterledger"
	"github.com/xingyuOrxiaoli/StarAgent/internal/clusterlimit"
	"github.com/xingyuOrxiaoli/StarAgent/internal/config"
	"github.com/xingyuOrxiaoli/StarAgent/internal/executor"
	"github.com/xingyuOrxiaoli/StarAgent/internal/logx"
	"github.com/xingyuOrxiaoli/StarAgent/internal/model"
	"github.com/xingyuOrxiaoli/StarAgent/internal/pgstore"
	"github.com/xingyuOrxiaoli/StarAgent/internal/ratelimit"
	"github.com/xingyuOrxiaoli/StarAgent/internal/server"
	"github.com/xingyuOrxiaoli/StarAgent/internal/store"
)

func main() {
	cfg, err := config.Load("configs/local.yaml")
	if err != nil {
		log.Fatalf("load config: %v", err)
	}

	var (
		st      store.TaskStore
		ledger  budget.LedgerStore
		limiter ratelimit.Admission
		hooks   *server.ClusterHooks
	)
	if cfg.Cluster.Enabled {
		st, ledger, limiter, hooks, err = wireCluster(cfg)
		if err != nil {
			log.Fatalf("wire cluster: %v", err)
		}
	} else {
		st, ledger, err = wireSingle(cfg)
		if err != nil {
			log.Fatalf("wire single-node: %v", err)
		}
	}
	defer st.Close()
	defer ledger.Close()

	remote := model.NewOpenAIClient(cfg.Model.Remote.BaseURL, cfg.Model.Remote.APIKey, cfg.Model.Remote.Model, "remote")
	remote.PriceCNYPer1MIn = 1.0 // 参考单价，按实际供应商调整
	remote.PriceCNYPer1MOut = 2.0
	local := model.NewOpenAIClient(cfg.Model.Local.BaseURL, cfg.Model.Local.APIKey, cfg.Model.Local.Model, "local")
	router := model.NewRouter(local, remote, cfg.Model.Policy, ledger)

	pool, err := executor.NewPool(1)
	if err != nil {
		log.Fatalf("start controlled Chromium: %v", err)
	}
	pool.ClusterAffinity = cfg.Cluster.Enabled
	defer pool.Close()
	go func() {
		ticker := time.NewTicker(30 * time.Minute)
		defer ticker.Stop()
		for range ticker.C {
			pool.SweepSessions(30 * time.Minute)
		}
	}()

	srv := server.NewWithLedger(cfg, st, router, pool, ledger, logx.New(os.Stdout))
	if limiter != nil {
		srv.Limiter = limiter
	}
	if hooks != nil {
		srv.StartCluster(hooks)
	}

	pprofSrv, err := server.StartPprof(cfg, logx.New(os.Stdout))
	if err != nil {
		log.Fatalf("start pprof: %v", err)
	}
	if pprofSrv != nil {
		log.Printf("AgentHarness pprof listening on %s", pprofSrv.Addr)
	}

	httpSrv := &http.Server{
		Addr:         cfg.Server.Addr,
		Handler:      srv.Handler(),
		ReadTimeout:  time.Duration(cfg.Server.ReadTimeoutSec) * time.Second,
		WriteTimeout: time.Duration(cfg.Server.WriteTimeoutSec) * time.Second,
		IdleTimeout:  120 * time.Second,
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		srv.Shutdown()
		if pprofSrv != nil {
			pprofCtx, pprofCancel := context.WithTimeout(context.Background(), 2*time.Second)
			_ = pprofSrv.Shutdown(pprofCtx)
			pprofCancel()
		}
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shutdownCtx)
	}()

	mode := "single"
	if cfg.Cluster.Enabled {
		mode = "cluster:" + cfg.Cluster.ReplicaID
	}
	log.Printf("AgentHarness listening on %s (policy=%s mode=%s)", cfg.Server.Addr, cfg.Model.Policy, mode)
	if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatalf("server error: %v", err)
	}
}

func wireSingle(cfg *config.Config) (store.TaskStore, budget.LedgerStore, error) {
	st, err := store.Open(cfg.Storage.SQLitePath)
	if err != nil {
		return nil, nil, err
	}
	ledger := budget.NewLedgerWithPolicy(
		time.Duration(cfg.Ledger.TTLSec)*time.Second,
		cfg.Ledger.MaxTasks, 200000, 5.0)
	ledger.StartJanitor(time.Duration(cfg.Ledger.SweepIntervalSec) * time.Second)
	return st, ledger, nil
}

func wireCluster(cfg *config.Config) (store.TaskStore, budget.LedgerStore, ratelimit.Admission, *server.ClusterHooks, error) {
	pg, err := pgstore.Open(cfg.Cluster.PostgresDSN)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	ledger, err := clusterledger.New(pg.DB(), 200000, 5.0)
	if err != nil {
		pg.Close()
		return nil, nil, nil, nil, err
	}
	ledger.SetTTL(time.Duration(cfg.Ledger.TTLSec) * time.Second)
	rdb := redis.NewClient(&redis.Options{Addr: cfg.Cluster.RedisAddr})
	if err := rdb.Ping(context.Background()).Err(); err != nil {
		rdb.Close()
		pg.Close()
		return nil, nil, nil, nil, err
	}
	leaseTTL := time.Duration(cfg.Cluster.LeaseTTLSec) * time.Second
	limiter := clusterlimit.New(rdb, cfg.RateLimit.RPM, cfg.RateLimit.TPM,
		cfg.RateLimit.MaxConcurrentTasks, leaseTTL, "harness")
	bus := clusterbus.New(rdb, "harness", 2000)
	maxAttempts := 1 // phase-1 fail-fast: expired lease becomes failed(LEASE_EXPIRED)
	if cfg.Cluster.AutoTakeover {
		maxAttempts = cfg.Cluster.MaxAttempts
	}
	hooks := &server.ClusterHooks{
		ReplicaID:   cfg.Cluster.ReplicaID,
		LeaseTTL:    leaseTTL,
		MaxAttempts: maxAttempts,
		Leases:      pg,
		Bus:         bus,
		Admission:   limiter,
	}
	return pg, ledger, limiter, hooks, nil
}
