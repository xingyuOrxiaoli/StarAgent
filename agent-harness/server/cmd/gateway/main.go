package main

import (
	"context"
	"flag"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:8080", "loopback listen address")
	upstreams := flag.String("upstreams", "127.0.0.1:8081,127.0.0.1:8082,127.0.0.1:8083", "comma-separated replica addresses")
	healthInterval := flag.Duration("health-interval", 5*time.Second, "upstream readiness probe interval")
	flag.Parse()

	if !strings.HasPrefix(*addr, "127.0.0.1:") && !strings.HasPrefix(*addr, "localhost:") {
		log.Fatal("gateway addr must bind loopback only")
	}
	g := NewGateway(strings.Split(*upstreams, ","), os.Getenv("HARNESS_LOCAL_TOKEN"))
	g.ProbeHealth()

	go func() {
		ticker := time.NewTicker(*healthInterval)
		defer ticker.Stop()
		for range ticker.C {
			g.ProbeHealth()
		}
	}()

	httpSrv := &http.Server{
		Addr:              *addr,
		Handler:           g.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shutdownCtx)
	}()

	log.Printf("AgentHarness gateway listening on %s (upstreams=%s)", *addr, *upstreams)
	if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatalf("gateway error: %v", err)
	}
}
