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

	"github.com/xingyuOrxiaoli/StarAgent/internal/budget"
	"github.com/xingyuOrxiaoli/StarAgent/internal/config"
	"github.com/xingyuOrxiaoli/StarAgent/internal/executor"
	"github.com/xingyuOrxiaoli/StarAgent/internal/logx"
	"github.com/xingyuOrxiaoli/StarAgent/internal/model"
	"github.com/xingyuOrxiaoli/StarAgent/internal/server"
	"github.com/xingyuOrxiaoli/StarAgent/internal/store"
)

func main() {
	cfg, err := config.Load("configs/local.yaml")
	if err != nil {
		log.Fatalf("load config: %v", err)
	}
	st, err := store.Open(cfg.Storage.SQLitePath)
	if err != nil {
		log.Fatalf("open store: %v", err)
	}
	defer st.Close()

	remote := model.NewOpenAIClient(cfg.Model.Remote.BaseURL, cfg.Model.Remote.APIKey, cfg.Model.Remote.Model, "remote")
	remote.PriceCNYPer1MIn = 1.0 // 参考单价，按实际供应商调整
	remote.PriceCNYPer1MOut = 2.0
	local := model.NewOpenAIClient(cfg.Model.Local.BaseURL, cfg.Model.Local.APIKey, cfg.Model.Local.Model, "local")

	ledger := budget.NewLedgerWithPolicy(
		time.Duration(cfg.Ledger.TTLSec)*time.Second,
		cfg.Ledger.MaxTasks, 200000, 5.0)
	ledger.StartJanitor(time.Duration(cfg.Ledger.SweepIntervalSec) * time.Second)
	defer ledger.Close()
	router := model.NewRouter(local, remote, cfg.Model.Policy, ledger)

	pool, err := executor.NewPool(1)
	if err != nil {
		log.Fatalf("start controlled Chromium: %v", err)
	}
	defer pool.Close()

	srv := server.NewWithLedger(cfg, st, router, pool, ledger, logx.New(os.Stdout))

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

	log.Printf("AgentHarness listening on %s (policy=%s)", cfg.Server.Addr, cfg.Model.Policy)
	if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatalf("server error: %v", err)
	}
}
