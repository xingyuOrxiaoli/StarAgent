package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSessionAffinityAndBodyRestore(t *testing.T) {
	a := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		_, _ = fmt.Fprintf(w, "A:%s", string(body))
	}))
	defer a.Close()
	b := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		_, _ = fmt.Fprintf(w, "B:%s", string(body))
	}))
	defer b.Close()

	g := NewGateway([]string{strings.TrimPrefix(a.URL, "http://"), strings.TrimPrefix(b.URL, "http://")}, "")
	ts := httptest.NewServer(g.Handler())
	defer ts.Close()

	body := `{"task_id":"t1","session_id":"same-session","instruction":"hello"}`
	var first string
	for i := 0; i < 8; i++ {
		resp, err := http.Post(ts.URL+"/tasks", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"instruction":"hello"`) {
			t.Fatalf("body not restored: %d %s", resp.StatusCode, string(raw))
		}
		target := string(raw[:1])
		if i == 0 {
			first = target
		} else if target != first {
			t.Fatalf("session affinity broken: %s != %s", target, first)
		}
	}
}

func TestHealthFailoverAndNoHealthyUpstream(t *testing.T) {
	a := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("A")) }))
	defer a.Close()
	b := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("B")) }))
	defer b.Close()
	addrA, addrB := strings.TrimPrefix(a.URL, "http://"), strings.TrimPrefix(b.URL, "http://")

	g := NewGateway([]string{addrA, addrB}, "")
	ts := httptest.NewServer(g.Handler())
	defer ts.Close()

	// Pick the upstream used by a stable key, then mark it unhealthy.
	addr, ok := g.pickByKey("session-x")
	if !ok {
		t.Fatal("expected healthy upstream")
	}
	for _, u := range g.upstreams {
		if u.addr == addr {
			u.healthy.Store(false)
		}
	}
	resp, err := http.Post(ts.URL+"/tasks", "application/json", strings.NewReader(`{"session_id":"session-x","instruction":"x"}`))
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	want := "A"
	if addr == addrA {
		want = "B"
	}
	if string(raw) != want {
		t.Fatalf("expected failover to %s, got %s", want, string(raw))
	}

	for _, u := range g.upstreams {
		u.healthy.Store(false)
	}
	resp, err = http.Get(ts.URL + "/gateway/healthz")
	if err != nil {
		t.Fatal(err)
	}
	var status map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&status)
	resp.Body.Close()
	if status["status"] != "ok" {
		t.Fatalf("gateway healthz failed: %+v", status)
	}
	resp, err = http.Get(ts.URL + "/tasks/t1")
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable || out["code"] != "SERVICE_UNAVAILABLE" {
		t.Fatalf("expected 503 SERVICE_UNAVAILABLE, got %d %+v", resp.StatusCode, out)
	}
}

func TestSSEStreamingPassThrough(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher := w.(http.Flusher)
		_, _ = fmt.Fprint(w, "id: 1\nevent: step\ndata: {}\n\n")
		flusher.Flush()
		_, _ = fmt.Fprint(w, "id: 2\nevent: end\ndata: {}\n\n")
		flusher.Flush()
	}))
	defer backend.Close()
	g := NewGateway([]string{strings.TrimPrefix(backend.URL, "http://")}, "")
	ts := httptest.NewServer(g.Handler())
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/tasks/t1/events")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), "event: step") || !strings.Contains(string(raw), "event: end") {
		t.Fatalf("SSE passthrough failed: %d %s", resp.StatusCode, string(raw))
	}
}
