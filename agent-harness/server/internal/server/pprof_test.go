package server

import (
	"crypto/subtle"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/xingyuOrxiaoli/StarAgent/internal/config"
)

func TestPprofHandlerExposesRuntimeProfilesOnly(t *testing.T) {
	ts := httptest.NewServer(NewPprofHandler(nil))
	defer ts.Close()

	for _, path := range []string{
		"/debug/pprof/",
		"/debug/pprof/goroutine?debug=1",
		"/debug/pprof/heap?gc=1",
		"/debug/pprof/allocs?debug=1",
		"/debug/pprof/cmdline",
	} {
		resp, err := http.Get(ts.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || len(body) == 0 {
			t.Fatalf("%s: expected 200 with body, got %d len=%d", path, resp.StatusCode, len(body))
		}
	}

	// Main API routes must never be exposed on the profiling mux.
	resp, err := http.Get(ts.URL + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 for /metrics on pprof mux, got %d", resp.StatusCode)
	}

	resp, err = http.Post(ts.URL+"/debug/pprof/", "text/plain", strings.NewReader(""))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 for POST on pprof index, got %d", resp.StatusCode)
	}
	resp, err = http.Post(ts.URL+"/debug/pprof/symbol", "text/plain", strings.NewReader(""))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for POST /debug/pprof/symbol, got %d", resp.StatusCode)
	}
}

func TestPprofHandlerTokenGate(t *testing.T) {
	matches := func(got string) bool {
		return subtle.ConstantTimeCompare([]byte(got), []byte("pprof-secret")) == 1
	}
	ts := httptest.NewServer(NewPprofHandler(matches))
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/debug/pprof/")
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized || out["code"] != "UNAUTHORIZED" {
		t.Fatalf("expected 401 UNAUTHORIZED, got %d %+v", resp.StatusCode, out)
	}

	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/debug/pprof/", nil)
	req.Header.Set("Authorization", "Bearer pprof-secret")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 with bearer token, got %d", resp.StatusCode)
	}

	resp, err = http.Get(ts.URL + "/debug/pprof/?token=pprof-secret")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 with query token, got %d", resp.StatusCode)
	}

	resp, err = http.Get(ts.URL + "/debug/pprof/?token=wrong")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for wrong token, got %d", resp.StatusCode)
	}
}

func TestStartPprofLoopbackOnlyAndShutdown(t *testing.T) {
	cfg := &config.Config{}
	cfg.Pprof.Enabled = false
	srv, err := StartPprof(cfg, nil)
	if err != nil || srv != nil {
		t.Fatalf("disabled pprof should return nil: srv=%v err=%v", srv, err)
	}

	cfg.Pprof.Enabled = true
	cfg.Pprof.Addr = "0.0.0.0:6060"
	if _, err := StartPprof(cfg, nil); err == nil || !strings.Contains(err.Error(), "loopback") {
		t.Fatalf("expected loopback validation error, got %v", err)
	}

	cfg.Pprof.Addr = "127.0.0.1:0"
	srv, err = StartPprof(cfg, nil)
	if err != nil || srv == nil {
		t.Fatalf("failed to start loopback pprof: srv=%v err=%v", srv, err)
	}
	resp, err := http.Get("http://" + srv.Addr + "/debug/pprof/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 from dedicated pprof listener, got %d", resp.StatusCode)
	}
	if err := srv.Close(); err != nil {
		t.Fatal(err)
	}
}
