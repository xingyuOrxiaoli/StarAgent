package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xingyuOrxiaoli/StarAgent/internal/agent"
	"github.com/xingyuOrxiaoli/StarAgent/internal/budget"
	"github.com/xingyuOrxiaoli/StarAgent/internal/config"
	"github.com/xingyuOrxiaoli/StarAgent/internal/contract"
	"github.com/xingyuOrxiaoli/StarAgent/internal/executor"
	"github.com/xingyuOrxiaoli/StarAgent/internal/logx"
	"github.com/xingyuOrxiaoli/StarAgent/internal/model"
	"github.com/xingyuOrxiaoli/StarAgent/internal/ratelimit"
	"github.com/xingyuOrxiaoli/StarAgent/internal/store"
)

type stubExec struct{ snap *contract.PageSnapshot }

func (s *stubExec) Snapshot(ctx context.Context, taskID, sessionID string) (*contract.PageSnapshot, error) {
	return s.snap, nil
}
func (s *stubExec) Act(ctx context.Context, a contract.Action, taskID, sessionID string) (*contract.PageSnapshot, error) {
	return s.snap, nil
}

type stubModel struct{}

func (s *stubModel) Name() string  { return "stub" }
func (s *stubModel) Route() string { return "remote" }
func (s *stubModel) Chat(ctx context.Context, req model.Request) (model.Response, error) {
	return model.Response{
		Model: "stub", Route: "remote", TokensIn: 50, TokensOut: 20, CostCNY: 0.001,
		ToolCalls: []model.ToolCall{{ID: "c1", Name: "finish", Arguments: `{"result":"done"}`}},
	}, nil
}

func newTestServer(t *testing.T) *Server {
	t.Helper()
	cfg := &config.Config{}
	cfg.Server.Addr = "127.0.0.1:8080"
	cfg.Server.LocalToken = "test-token"
	cfg.Pprof.Enabled = true
	cfg.Pprof.Addr = "127.0.0.1:6060"
	cfg.Budget = contract.DefaultBudget()
	cfg.RateLimit.RPM, cfg.RateLimit.TPM, cfg.RateLimit.MaxConcurrentTasks = 600, 600000, 4
	st, err := store.Open(filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	raw := executor.RawPage{URL: "https://example.test"}
	snap := executor.BuildSnapshot(raw, "t1", "s1")
	s := New(cfg, st, model.NewRouter(&stubModel{}, nil, "remote_only", nil), &stubExec{snap: snap})
	s.Router = model.NewRouter(&stubModel{}, nil, "remote_only", s.Ledger)
	return s
}

func TestHealthzAndAuth(t *testing.T) {
	s := newTestServer(t)
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", resp.StatusCode)
	}

	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/healthz", nil)
	req.Header.Set("Authorization", "Bearer test-token")
	resp2, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp2.StatusCode)
	}
}

func TestCreateTaskAndTraceReplay(t *testing.T) {
	s := newTestServer(t)
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	body := []byte(`{"task_id":"task-1","session_id":"s1","instruction":"填写表单"}`)
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/tasks", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer test-token")
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("expected 202, got %d", resp.StatusCode)
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		tr, _ := http.NewRequest(http.MethodGet, ts.URL+"/tasks/task-1/trace", nil)
		tr.Header.Set("Authorization", "Bearer test-token")
		r, err := http.DefaultClient.Do(tr)
		if err == nil {
			var out struct {
				Steps []contract.StepTrace `json:"steps"`
			}
			_ = json.NewDecoder(r.Body).Decode(&out)
			r.Body.Close()
			if len(out.Steps) == 1 {
				return
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("trace step not recorded")
}

func doAuth(t *testing.T, method, url string, body []byte) *http.Response {
	t.Helper()
	var req *http.Request
	if body != nil {
		req, _ = http.NewRequest(method, url, bytes.NewReader(body))
	} else {
		req, _ = http.NewRequest(method, url, nil)
	}
	req.Header.Set("Authorization", "Bearer test-token")
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func waitTaskStatus(t *testing.T, tsURL, id, want string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		resp := doAuth(t, http.MethodGet, tsURL+"/tasks/"+id, nil)
		var rec contract.TaskRecord
		_ = json.NewDecoder(resp.Body).Decode(&rec)
		resp.Body.Close()
		if rec.Status == want {
			return
		}
		time.Sleep(30 * time.Millisecond)
	}
	t.Fatalf("task %s did not reach status %s", id, want)
}

func TestTaskStatusHistoryAndIdempotency(t *testing.T) {
	s := newTestServer(t)
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	body := []byte(`{"task_id":"task-hist","session_id":"s1","instruction":"填写表单"}`)
	resp := doAuth(t, http.MethodPost, ts.URL+"/tasks", body)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("expected 202, got %d", resp.StatusCode)
	}
	resp.Body.Close()
	waitTaskStatus(t, ts.URL, "task-hist", contract.TaskSucceeded)

	resp = doAuth(t, http.MethodGet, ts.URL+"/tasks?limit=10", nil)
	var list struct {
		Tasks []contract.TaskRecord `json:"tasks"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&list)
	resp.Body.Close()
	if len(list.Tasks) != 1 || list.Tasks[0].Status != contract.TaskSucceeded {
		t.Fatalf("unexpected task list: %+v", list.Tasks)
	}

	resp = doAuth(t, http.MethodPost, ts.URL+"/tasks", body)
	var replay map[string]string
	_ = json.NewDecoder(resp.Body).Decode(&replay)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || replay["idempotent"] != "true" {
		t.Fatalf("expected idempotent replay, got %d %+v", resp.StatusCode, replay)
	}

	resp = doAuth(t, http.MethodGet, ts.URL+"/tasks/task-hist/trace", nil)
	var tr struct {
		Steps []contract.StepTrace `json:"steps"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&tr)
	resp.Body.Close()
	if len(tr.Steps) != 1 {
		t.Fatalf("idempotent resubmit must not re-run task, got %d steps", len(tr.Steps))
	}
}

func TestUsageEndpoint(t *testing.T) {
	s := newTestServer(t)
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	body := []byte(`{"task_id":"task-usage","session_id":"s1","instruction":"填写表单"}`)
	resp := doAuth(t, http.MethodPost, ts.URL+"/tasks", body)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("expected 202, got %d", resp.StatusCode)
	}
	resp.Body.Close()
	waitTaskStatus(t, ts.URL, "task-usage", contract.TaskSucceeded)

	resp = doAuth(t, http.MethodGet, ts.URL+"/tasks/task-usage/usage", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	var out struct {
		Used      budget.ChargeResult `json:"used"`
		Remaining map[string]any      `json:"remaining"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&out)
	resp.Body.Close()
	if len(out.Remaining) != 4 || out.Used.Steps != 1 || out.Used.TokensUsed <= 0 {
		t.Fatalf("unexpected usage payload: %+v", out)
	}
}

type blockingModel struct{}

func (s *blockingModel) Name() string  { return "blocking" }
func (s *blockingModel) Route() string { return "remote" }
func (s *blockingModel) Chat(ctx context.Context, req model.Request) (model.Response, error) {
	<-ctx.Done()
	return model.Response{}, ctx.Err()
}

func TestSubscriberDisconnectDoesNotCancelAndExplicitCancelWorks(t *testing.T) {
	s := newTestServer(t)
	s.Router = model.NewRouter(&blockingModel{}, nil, "remote_only", nil)
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	body := []byte(`{"task_id":"task-cancel","session_id":"s1","instruction":"长任务"}`)
	resp := doAuth(t, http.MethodPost, ts.URL+"/tasks", body)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("expected 202, got %d", resp.StatusCode)
	}
	resp.Body.Close()

	// Two independent subscribers connect and disconnect; neither may cancel the task.
	for i := 0; i < 2; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/tasks/task-cancel/events", nil)
		req.Header.Set("Authorization", "Bearer test-token")
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, r.Body)
		r.Body.Close()
		cancel()
	}
	waitTaskStatus(t, ts.URL, "task-cancel", contract.TaskRunning)

	resp = doAuth(t, http.MethodPost, ts.URL+"/tasks/task-cancel/cancel", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on cancel, got %d", resp.StatusCode)
	}
	resp.Body.Close()
	waitTaskStatus(t, ts.URL, "task-cancel", contract.TaskCancelled)
}

func TestMetricsEndpoint(t *testing.T) {
	s := newTestServer(t)
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	resp := doAuth(t, http.MethodGet, ts.URL+"/metrics", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	var before struct {
		Tasks map[string]any `json:"tasks"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&before)
	resp.Body.Close()
	if before.Tasks["submitted"] != float64(0) {
		t.Fatalf("expected zero submitted, got %+v", before.Tasks)
	}

	resp = doAuth(t, http.MethodPost, ts.URL+"/tasks", []byte(`{"task_id":"task-metrics","session_id":"s1","instruction":"填写表单"}`))
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("expected 202, got %d", resp.StatusCode)
	}
	resp.Body.Close()
	waitTaskStatus(t, ts.URL, "task-metrics", contract.TaskSucceeded)

	resp = doAuth(t, http.MethodGet, ts.URL+"/metrics", nil)
	var out struct {
		Tasks        map[string]any `json:"tasks"`
		Limits       map[string]any `json:"limits"`
		RemoteBudget map[string]any `json:"remote_budget"`
		Ledger       map[string]any `json:"ledger"`
		Profiling    map[string]any `json:"profiling"`
		Deps         map[string]any `json:"dependencies"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&out)
	resp.Body.Close()
	if out.Tasks["submitted"] != float64(1) || out.Tasks["succeeded"] != float64(1) || out.Tasks["running"] != float64(0) {
		t.Fatalf("unexpected task metrics: %+v", out.Tasks)
	}
	if out.Limits["max_concurrent"] != float64(4) || out.Limits["in_flight"] != float64(0) {
		t.Fatalf("unexpected limiter metrics: %+v", out.Limits)
	}
	if out.RemoteBudget["used_tokens"] != float64(70) {
		t.Fatalf("unexpected remote budget metrics: %+v", out.RemoteBudget)
	}
	if out.Deps["external_cache"] != "none" || out.Deps["storage"] != "sqlite" {
		t.Fatalf("unexpected dependency metrics: %+v", out.Deps)
	}
	if out.Ledger["ttl_sec"] != float64(600) || out.Ledger["max_tasks"] != float64(4096) {
		t.Fatalf("unexpected ledger metrics: %+v", out.Ledger)
	}
	if out.Profiling["enabled"] != true || out.Profiling["addr"] != "127.0.0.1:6060" {
		t.Fatalf("unexpected profiling metrics: %+v", out.Profiling)
	}
}

func TestRateLimitFastRejectReturns429(t *testing.T) {
	s := newTestServer(t)
	s.Cfg.RateLimit.MaxConcurrentTasks = 1
	s.Limiter = ratelimit.New(600, 600000, 1)
	s.Router = model.NewRouter(&blockingModel{}, nil, "remote_only", s.Ledger)
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	resp := doAuth(t, http.MethodPost, ts.URL+"/tasks", []byte(`{"task_id":"task-hold","session_id":"s1","instruction":"占用并发槽"}`))
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("expected 202, got %d", resp.StatusCode)
	}
	resp.Body.Close()
	waitTaskStatus(t, ts.URL, "task-hold", contract.TaskRunning)

	// Second task must be rejected synchronously with 429, never entering SQLite.
	start := time.Now()
	resp = doAuth(t, http.MethodPost, ts.URL+"/tasks", []byte(`{"task_id":"task-reject","session_id":"s1","instruction":"应被限流拒绝"}`))
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	resp.Body.Close()
	elapsed := time.Since(start)
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("expected 429, got %d %+v", resp.StatusCode, out)
	}
	if out["code"] != "RATE_LIMITED" || out["dimension"] != "concurrency" || out["request_id"] == "" {
		t.Fatalf("unexpected rate-limit error body: %+v", out)
	}
	if resp.Header.Get("Retry-After") == "" || elapsed > 200*time.Millisecond {
		t.Fatalf("expected Retry-After header and fast response, got header=%q elapsed=%v", resp.Header.Get("Retry-After"), elapsed)
	}

	resp = doAuth(t, http.MethodGet, ts.URL+"/tasks/task-reject", nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("rejected task must not be persisted, got %d", resp.StatusCode)
	}

	resp = doAuth(t, http.MethodGet, ts.URL+"/metrics", nil)
	var metrics struct {
		Tasks map[string]any `json:"tasks"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&metrics)
	resp.Body.Close()
	if metrics.Tasks["rate_limited"] != float64(1) {
		t.Fatalf("expected rate_limited=1, got %+v", metrics.Tasks)
	}

	// Release the slot and retry the same task_id: idempotency table stayed clean.
	resp = doAuth(t, http.MethodPost, ts.URL+"/tasks/task-hold/cancel", nil)
	resp.Body.Close()
	waitTaskStatus(t, ts.URL, "task-hold", contract.TaskCancelled)

	s.Router = model.NewRouter(&stubModel{}, nil, "remote_only", s.Ledger)
	resp = doAuth(t, http.MethodPost, ts.URL+"/tasks", []byte(`{"task_id":"task-reject","session_id":"s1","instruction":"重试"}`))
	resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("expected retry to succeed after slot release, got %d", resp.StatusCode)
	}
	waitTaskStatus(t, ts.URL, "task-reject", contract.TaskSucceeded)
}

func TestEnterpriseRequestGuards(t *testing.T) {
	s := newTestServer(t)
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	cases := []struct {
		name string
		body string
		code string
	}{
		{"invalid task id", `{"task_id":"../escape","instruction":"hello"}`, "BAD_REQUEST"},
		{"empty instruction", `{"task_id":"ok1","instruction":"   "}`, "BAD_REQUEST"},
		{"dangerous start_url", `{"task_id":"ok2","instruction":"hello","start_url":"file:///etc/passwd"}`, "BAD_REQUEST"},
		{"oversized instruction", `{"task_id":"ok3","instruction":"` + string(bytes.Repeat([]byte("a"), 4001)) + `"}`, "BAD_REQUEST"},
	}
	for _, tc := range cases {
		resp := doAuth(t, http.MethodPost, ts.URL+"/tasks", []byte(tc.body))
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest || out["code"] != tc.code {
			t.Fatalf("%s: expected 400 %s, got %d %+v", tc.name, tc.code, resp.StatusCode, out)
		}
		if rid := resp.Header.Get("X-Request-ID"); rid == "" || out["request_id"] != rid {
			t.Fatalf("%s: missing or mismatched request_id: header=%q body=%v", tc.name, rid, out["request_id"])
		}
	}

	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/healthz?token=secret-should-not-be-logged", nil)
	req.Header.Set("Authorization", "Bearer test-token")
	req.Header.Set("X-Request-ID", "custom-trace-01")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.Header.Get("X-Request-ID") != "custom-trace-01" {
		t.Fatal("custom X-Request-ID not propagated")
	}
}

func TestReadinessProbe(t *testing.T) {
	s := newTestServer(t)
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	resp := doAuth(t, http.MethodGet, ts.URL+"/healthz?probe=ready", nil)
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || out["ready"] != true {
		t.Fatalf("expected ready, got %d %+v", resp.StatusCode, out)
	}

	_ = s.Store.Close()
	resp = doAuth(t, http.MethodGet, ts.URL+"/healthz?probe=ready", nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when store closed, got %d", resp.StatusCode)
	}
}

func TestShutdownCancelsRunningTasks(t *testing.T) {
	s := newTestServer(t)
	s.Router = model.NewRouter(&blockingModel{}, nil, "remote_only", s.Ledger)
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	resp := doAuth(t, http.MethodPost, ts.URL+"/tasks", []byte(`{"task_id":"task-shutdown","session_id":"s1","instruction":"长任务"}`))
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("expected 202, got %d", resp.StatusCode)
	}
	resp.Body.Close()
	waitTaskStatus(t, ts.URL, "task-shutdown", contract.TaskRunning)

	s.Shutdown()
	waitTaskStatus(t, ts.URL, "task-shutdown", contract.TaskCancelled)
}

func TestSSEBufferOverflowBounded(t *testing.T) {
	s := newTestServer(t)
	s.Log = logx.New(io.Discard)
	ctx, cancel := context.WithCancel(context.Background())
	rt := &runningTask{cancel: cancel}
	for i := 0; i < maxEventsPerTask+50; i++ {
		s.emit(rt, "overflow-task", agent.Event{Type: "step", TaskID: "overflow-task", StepSeq: i, Message: "x"})
	}
	rt.mu.Lock()
	n, ov := len(rt.events), rt.overflow
	rt.mu.Unlock()
	if n != maxEventsPerTask || !ov || ctx.Err() == nil {
		t.Fatalf("expected bounded %d events, overflow and cancel; got n=%d overflow=%v err=%v", maxEventsPerTask, n, ov, ctx.Err())
	}
}

func TestInvalidSessionIDRejected(t *testing.T) {
	s := newTestServer(t)
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	for _, body := range []string{
		`{"task_id":"bad-session-1","session_id":"a:b*","instruction":"x"}`,
		`{"task_id":"bad-session-2","session_id":"` + strings.Repeat("a", 65) + `","instruction":"x"}`,
	} {
		resp := doAuth(t, http.MethodPost, ts.URL+"/tasks", []byte(body))
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("invalid session_id must be rejected with 400, got %d", resp.StatusCode)
		}
	}
}
