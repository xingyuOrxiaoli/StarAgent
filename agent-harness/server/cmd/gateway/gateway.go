// Package main provides a loopback-only reverse proxy for multi-replica local clusters.
// POST /tasks is routed by consistent hash of session_id for browser session affinity;
// all other endpoints can land on any replica because state lives in PostgreSQL/Redis.
package main

import (
	"bytes"
	"encoding/json"
	"hash/fnv"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"sort"
	"strings"
	"sync/atomic"
	"time"
)

type upstream struct {
	addr    string
	healthy atomic.Bool
}

type vnode struct {
	hash uint64
	addr string
}

// Gateway routes requests to healthy local replicas.
type Gateway struct {
	upstreams []*upstream
	ring      []vnode // sorted by hash, 64 virtual nodes per replica
	rr        atomic.Uint64
	token     string // only for readiness probes, never logged
	client    *http.Client
}

// NewGateway constructs a gateway from upstream addresses (host:port).
func NewGateway(addrs []string, token string) *Gateway {
	g := &Gateway{token: token, client: &http.Client{Timeout: 2 * time.Second}}
	seen := map[string]bool{}
	for _, raw := range addrs {
		addr := strings.TrimSpace(raw)
		if addr == "" || seen[addr] {
			continue
		}
		seen[addr] = true
		u := &upstream{addr: addr}
		u.healthy.Store(true)
		g.upstreams = append(g.upstreams, u)
	}

	const vnodes = 64
	for _, u := range g.upstreams {
		for i := 0; i < vnodes; i++ {
			g.ring = append(g.ring, vnode{hash: hash64(u.addr + "#" + itoa(i)), addr: u.addr})
		}
	}
	sort.Slice(g.ring, func(i, j int) bool { return g.ring[i].hash < g.ring[j].hash })
	return g
}

// ProbeHealth refreshes each upstream's readiness state.
func (g *Gateway) ProbeHealth() {
	for _, u := range g.upstreams {
		req, err := http.NewRequest(http.MethodGet, "http://"+u.addr+"/healthz?probe=ready", nil)
		if err == nil && g.token != "" {
			req.Header.Set("Authorization", "Bearer "+g.token)
		}
		ok := false
		if err == nil {
			resp, err := g.client.Do(req)
			if err == nil {
				ok = resp.StatusCode == http.StatusOK
				resp.Body.Close()
			}
		}
		u.healthy.Store(ok)
	}
}

func (g *Gateway) healthyAddrs() map[string]bool {
	out := map[string]bool{}
	for _, u := range g.upstreams {
		if u.healthy.Load() {
			out[u.addr] = true
		}
	}
	return out
}

// pickByKey maps a key to a healthy replica on the consistent hash ring.
func (g *Gateway) pickByKey(key string) (string, bool) {
	healthy := g.healthyAddrs()
	if len(healthy) == 0 {
		return "", false
	}
	h := hash64(key)
	start := sort.Search(len(g.ring), func(i int) bool { return g.ring[i].hash >= h }) % len(g.ring)
	for i := 0; i < len(g.ring); i++ {
		candidate := g.ring[(start+i)%len(g.ring)].addr
		if healthy[candidate] {
			return candidate, true
		}
	}
	for addr := range healthy {
		return addr, true
	}
	return "", false
}

// Handler returns the HTTP handler with streaming-capable reverse proxy.
func (g *Gateway) Handler() http.Handler {
	proxy := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(&url.URL{Scheme: "http", Host: g.selectUpstream(pr.In)})
			// sessionKey replaces pr.In.Body; sync the outbound clone to the restored body.
			pr.Out.Body = pr.In.Body
			pr.SetXForwarded()
		},
		FlushInterval: -1,
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"error": "no healthy upstream", "code": "SERVICE_UNAVAILABLE",
			})
		},
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/gateway/healthz" {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": "ok", "upstreams": g.upstreamStatus(),
			})
			return
		}
		proxy.ServeHTTP(w, r)
	})
}

func (g *Gateway) upstreamStatus() map[string]bool {
	out := map[string]bool{}
	for _, u := range g.upstreams {
		out[u.addr] = u.healthy.Load()
	}
	return out
}

func (g *Gateway) selectUpstream(r *http.Request) string {
	if r.Method == http.MethodPost && r.URL.Path == "/tasks" {
		if addr, ok := g.pickByKey(sessionKey(r)); ok {
			return addr
		}
		return ""
	}
	if r.URL.Path == "/healthz" || r.URL.Path == "/metrics" {
		healthy := g.healthyAddrs()
		if len(healthy) == 0 {
			return ""
		}
		var addrs []string
		for addr := range healthy {
			addrs = append(addrs, addr)
		}
		sort.Strings(addrs)
		return addrs[g.rr.Add(1)%uint64(len(addrs))]
	}
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	key := r.URL.Path
	if len(parts) >= 2 && parts[0] == "tasks" {
		key = parts[1]
	}
	if addr, ok := g.pickByKey(key); ok {
		return addr
	}
	return ""
}

// sessionKey reads session_id from a POST /tasks body and restores the body.
func sessionKey(r *http.Request) string {
	if r.Body == nil {
		return "default"
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 64<<10))
	if err != nil {
		return "default"
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	var payload struct {
		SessionID string `json:"session_id"`
		TaskID    string `json:"task_id"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return "default"
	}
	if payload.SessionID != "" {
		return payload.SessionID
	}
	if payload.TaskID != "" {
		return payload.TaskID
	}
	return "default"
}

func hash64(s string) uint64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(s))
	return h.Sum64()
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}
