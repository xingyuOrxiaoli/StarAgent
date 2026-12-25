package server

import (
	"crypto/subtle"
	"fmt"
	"net"
	"net/http"
	"net/http/pprof"
	"strings"
	"time"

	"github.com/xingyuOrxiaoli/StarAgent/internal/config"
	"github.com/xingyuOrxiaoli/StarAgent/internal/logx"
)

// NewPprofHandler builds a private mux exposing runtime/pprof endpoints only.
// http.DefaultServeMux is never used, so profiling cannot leak into the main API.
// When tokenMatches is non-nil, Authorization: Bearer or ?token= is required
// (query token makes `go tool pprof` usable on loopback with token auth enabled).
func NewPprofHandler(tokenMatches func(string) bool) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/debug/pprof/", pprof.Index)
	mux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
	mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	mux.HandleFunc("/debug/pprof/symbol", pprof.Symbol) // go tool pprof may POST symbols
	mux.HandleFunc("/debug/pprof/trace", pprof.Trace)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if tokenMatches != nil && !tokenMatches(pprofToken(r)) {
			writeErr(w, http.StatusUnauthorized, "invalid local token")
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			if r.URL.Path != "/debug/pprof/symbol" || r.Method != http.MethodPost {
				w.Header().Set("Allow", "GET, HEAD")
				writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
				return
			}
		}
		w.Header().Set("Cache-Control", "no-store")
		mux.ServeHTTP(w, r)
	})
}

func pprofToken(r *http.Request) string {
	got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if got == "" {
		got = r.URL.Query().Get("token")
	}
	return got
}

// StartPprof binds a dedicated loopback listener for profiling, keeping CPU/heap
// profiling traffic off the main HTTP+SSE listener. Returns nil when disabled.
// The caller must shut down the returned server during graceful shutdown.
func StartPprof(cfg *config.Config, log *logx.Logger) (*http.Server, error) {
	if cfg == nil || !cfg.Pprof.Enabled {
		return nil, nil
	}
	if !config.IsLoopbackAddr(cfg.Pprof.Addr) {
		return nil, fmt.Errorf("pprof addr must bind loopback only, got %q", cfg.Pprof.Addr)
	}
	ln, err := net.Listen("tcp", cfg.Pprof.Addr)
	if err != nil {
		return nil, err
	}
	var tokenMatches func(string) bool
	if cfg.Server.LocalToken != "" {
		want := cfg.Server.LocalToken
		tokenMatches = func(got string) bool {
			return subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
		}
	}
	srv := &http.Server{
		Addr:         ln.Addr().String(),
		Handler:      NewPprofHandler(tokenMatches),
		ReadTimeout:  30 * time.Second,
		WriteTimeout: 120 * time.Second, // allow ?seconds=30 CPU profiles
		IdleTimeout:  60 * time.Second,
	}
	go func() {
		if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed && log != nil {
			log.Warn("pprof_server_error", map[string]any{"error": err.Error()})
		}
	}()
	return srv, nil
}
