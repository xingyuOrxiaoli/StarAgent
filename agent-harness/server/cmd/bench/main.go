// Command bench runs a reproducible local concurrency load test against
// AgentHarness. With no -target it spins up an in-process stub runtime so the
// report is deterministic and needs neither Chromium nor external APIs.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/xingyuOrxiaoli/StarAgent/internal/config"
	"github.com/xingyuOrxiaoli/StarAgent/internal/contract"
	"github.com/xingyuOrxiaoli/StarAgent/internal/executor"
	"github.com/xingyuOrxiaoli/StarAgent/internal/model"
	httpserver "github.com/xingyuOrxiaoli/StarAgent/internal/server"
	"github.com/xingyuOrxiaoli/StarAgent/internal/store"
)

type benchModel struct{}

func (benchModel) Name() string  { return "bench-stub" }
func (benchModel) Route() string { return "remote" }
func (benchModel) Chat(ctx context.Context, req model.Request) (model.Response, error) {
	return model.Response{
		Model: "bench-stub", Route: "remote", TokensIn: 100, TokensOut: 40, CostCNY: 0.002,
		ToolCalls: []model.ToolCall{{ID: "c1", Name: "finish", Arguments: `{"result":"bench ok"}`}},
	}, nil
}

type benchExec struct{ snap *contract.PageSnapshot }

func (b benchExec) Snapshot(ctx context.Context, taskID, sessionID string) (*contract.PageSnapshot, error) {
	return b.snap, nil
}
func (b benchExec) Act(ctx context.Context, a contract.Action, taskID, sessionID string) (*contract.PageSnapshot, error) {
	return b.snap, nil
}

type sample struct {
	TaskID    string  `json:"task_id"`
	Status    string  `json:"status"`
	LatencyMS float64 `json:"latency_ms"`
	Result    string  `json:"result,omitempty"`
}

type report struct {
	Mode           string         `json:"mode"`
	Target         string         `json:"target"`
	Requests       int            `json:"requests"`
	Concurrency    int            `json:"concurrency"`
	MaxConcurrent  int            `json:"max_concurrent"`
	RPM            float64        `json:"rpm"`
	TPM            int            `json:"tpm"`
	ElapsedMS      int64          `json:"elapsed_ms"`
	Accepted       int            `json:"accepted"`
	Succeeded      int            `json:"succeeded"`
	Rejected       int            `json:"rejected"`
	RateLimited    int            `json:"rate_limited"`
	Timeout        int            `json:"timeout"`
	ThroughputRPS  float64        `json:"throughput_rps"`
	SuccessRate    float64        `json:"success_rate"`
	P50LatencyMS   float64        `json:"p50_latency_ms"`
	P95LatencyMS   float64        `json:"p95_latency_ms"`
	P99LatencyMS   float64        `json:"p99_latency_ms"`
	MaxLatencyMS   float64        `json:"max_latency_ms"`
	RuntimeMetrics map[string]any `json:"runtime_metrics"`
	ExternalCache  string         `json:"external_cache"`
}

func main() {
	requests := flag.Int("requests", 64, "total tasks to submit")
	concurrency := flag.Int("concurrency", 16, "parallel client workers")
	rpm := flag.Float64("rpm", 6000, "model calls per minute ceiling")
	tpm := flag.Int("tpm", 600000, "tokens per minute ceiling")
	maxConcurrent := flag.Int("max-concurrent", 8, "server-side concurrent task ceiling")
	token := flag.String("token", "bench-token", "local bearer token")
	target := flag.String("target", "", "external server URL; empty means in-process stub")
	cluster := flag.Bool("cluster", false, "in-process multi-replica cluster backed by local Redis + PostgreSQL")
	replicas := flag.Int("replicas", 3, "number of in-process replicas when -cluster is set")
	prefix := flag.String("prefix", "", "unique task_id prefix; auto-generated when empty")
	out := flag.String("out", "", "optional JSON report path")
	timeoutMS := flag.Int("timeout-ms", 10000, "per-task completion timeout")
	flag.Parse()

	taskPrefix := *prefix
	if taskPrefix == "" {
		taskPrefix = fmt.Sprintf("bench-%d-", time.Now().UnixNano())
	}
	mode := "single"
	var cleanup func()
	url := *target
	if url == "" {
		var srv *httptest.Server
		var err error
		if *cluster {
			mode = "cluster"
			srv, cleanup, err = startClusterInProcess(*token, *rpm, *tpm, *maxConcurrent, *replicas, taskPrefix)
		} else {
			srv, cleanup, err = startInProcess(*token, *rpm, *tpm, *maxConcurrent)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "start in-process server:", err)
			os.Exit(1)
		}
		url = srv.URL
		defer cleanup()
	}

	client := &http.Client{Timeout: 15 * time.Second}
	started := time.Now()
	samples := make([]sample, *requests)
	jobs := make(chan int, *requests)
	for i := 0; i < *requests; i++ {
		jobs <- i
	}
	close(jobs)

	var wg sync.WaitGroup
	for w := 0; w < *concurrency; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				samples[i] = runOne(client, url, *token, taskPrefix, i, time.Duration(*timeoutMS)*time.Millisecond)
			}
		}()
	}
	wg.Wait()
	elapsed := time.Since(started)

	rep := buildReport(url, *requests, *concurrency, *rpm, *tpm, *maxConcurrent, elapsed, samples)
	rep.Mode = mode
	rep.RuntimeMetrics = fetchMetrics(client, url, *token)
	if m, ok := rep.RuntimeMetrics["dependencies"].(map[string]any); ok {
		rep.ExternalCache, _ = m["external_cache"].(string)
	}
	if *cluster {
		rep.ExternalCache = "redis+postgresql"
	}
	if *out != "" {
		if err := os.MkdirAll(filepath.Dir(*out), 0755); err != nil {
			fmt.Fprintln(os.Stderr, "create report dir:", err)
			os.Exit(1)
		}
		b, _ := json.MarshalIndent(rep, "", "  ")
		if err := os.WriteFile(*out, b, 0644); err != nil {
			fmt.Fprintln(os.Stderr, "write report:", err)
			os.Exit(1)
		}
	}
	printReport(rep)
}

func startInProcess(token string, rpm float64, tpm, maxConcurrent int) (*httptest.Server, func(), error) {
	cfg := &config.Config{}
	cfg.Server.Addr = "127.0.0.1:0"
	cfg.Server.LocalToken = token
	cfg.Budget = contract.DefaultBudget()
	cfg.RateLimit.RPM, cfg.RateLimit.TPM, cfg.RateLimit.MaxConcurrentTasks = rpm, tpm, maxConcurrent

	st, err := store.Open(":memory:")
	if err != nil {
		return nil, nil, err
	}
	snap := executor.BuildSnapshot(executor.RawPage{URL: "https://bench.test", VisibleText: "压测页面"}, "t", "s")
	router := model.NewRouter(benchModel{}, benchModel{}, "remote_only", nil)
	srv := httpserver.New(cfg, st, router, benchExec{snap: snap})
	ts := httptest.NewServer(srv.Handler())
	return ts, func() { ts.Close(); _ = st.Close() }, nil
}

func runOne(client *http.Client, url, token, prefix string, idx int, timeout time.Duration) sample {
	id := fmt.Sprintf("%s%d", prefix, idx)
	start := time.Now()
	s := sample{TaskID: id}

	body := []byte(fmt.Sprintf(`{"task_id":%q,"session_id":"bench","instruction":"压测任务"}`, id))
	req, _ := http.NewRequest(http.MethodPost, url+"/tasks", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		s.Status, s.Result = "error", err.Error()
		s.LatencyMS = float64(time.Since(start).Microseconds()) / 1000
		return s
	}
	retryAfter := resp.Header.Get("Retry-After")
	resp.Body.Close()
	if resp.StatusCode == http.StatusTooManyRequests {
		s.Status = "rate_limited"
		s.Result = "retry_after=" + retryAfter
		s.LatencyMS = float64(time.Since(start).Microseconds()) / 1000
		return s
	}
	if resp.StatusCode != http.StatusAccepted {
		s.Status, s.Result = "error", fmt.Sprintf("submit status %d", resp.StatusCode)
		s.LatencyMS = float64(time.Since(start).Microseconds()) / 1000
		return s
	}

	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		req, _ := http.NewRequest(http.MethodGet, url+"/tasks/"+id, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		r, err := client.Do(req)
		if err == nil {
			var rec contract.TaskRecord
			_ = json.NewDecoder(r.Body).Decode(&rec)
			r.Body.Close()
			if rec.Status == contract.TaskSucceeded || rec.Status == contract.TaskFailed || rec.Status == contract.TaskCancelled {
				s.Status = rec.Status
				s.Result = rec.Result
				s.LatencyMS = float64(time.Since(start).Microseconds()) / 1000
				return s
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	s.Status, s.Result = "timeout", "task did not settle"
	s.LatencyMS = float64(time.Since(start).Microseconds()) / 1000
	return s
}

func buildReport(url string, requests, concurrency int, rpm float64, tpm, maxConcurrent int, elapsed time.Duration, samples []sample) report {
	rep := report{
		Target: url, Requests: requests, Concurrency: concurrency,
		MaxConcurrent: maxConcurrent, RPM: rpm, TPM: tpm,
		ElapsedMS: elapsed.Milliseconds(), ExternalCache: "none",
	}
	var latencies []float64
	for _, s := range samples {
		if s.Status == contract.TaskSucceeded {
			rep.Succeeded++
		} else if s.Status == contract.TaskFailed {
			rep.Rejected++
		} else if s.Status == "rate_limited" {
			rep.RateLimited++
		} else if s.Status == "timeout" {
			rep.Timeout++
		}
		if s.Status == contract.TaskSucceeded || s.Status == contract.TaskFailed || s.Status == "rate_limited" {
			if s.Status != "rate_limited" {
				rep.Accepted++
			}
			latencies = append(latencies, s.LatencyMS)
		}
	}
	sort.Float64s(latencies)
	if elapsed.Seconds() > 0 {
		rep.ThroughputRPS = float64(rep.Succeeded) / elapsed.Seconds()
	}
	if requests > 0 {
		rep.SuccessRate = float64(rep.Succeeded) / float64(requests) * 100
	}
	if len(latencies) > 0 {
		rep.P50LatencyMS = percentile(latencies, 50)
		rep.P95LatencyMS = percentile(latencies, 95)
		rep.P99LatencyMS = percentile(latencies, 99)
		rep.MaxLatencyMS = latencies[len(latencies)-1]
	}
	return rep
}

func percentile(sorted []float64, p int) float64 {
	if len(sorted) == 0 {
		return 0
	}
	idx := int(float64(len(sorted)-1) * float64(p) / 100)
	return sorted[idx]
}

func fetchMetrics(client *http.Client, url, token string) map[string]any {
	req, _ := http.NewRequest(http.MethodGet, url+"/metrics", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := client.Do(req)
	if err != nil {
		return map[string]any{}
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return out
}

func printReport(r report) {
	fmt.Printf("AgentHarness local bench | mode=%s target=%s external_cache=%s\n", r.Mode, r.Target, r.ExternalCache)
	fmt.Printf("config    : requests=%d workers=%d max_concurrent=%d rpm=%.0f tpm=%d\n",
		r.Requests, r.Concurrency, r.MaxConcurrent, r.RPM, r.TPM)
	fmt.Printf("result    : succeeded=%d rejected=%d rate_limited=%d timeout=%d success_rate=%.1f%% elapsed=%dms throughput=%.1f req/s\n",
		r.Succeeded, r.Rejected, r.RateLimited, r.Timeout, r.SuccessRate, r.ElapsedMS, r.ThroughputRPS)
	fmt.Printf("latency   : p50=%.1fms p95=%.1fms p99=%.1fms max=%.1fms\n",
		r.P50LatencyMS, r.P95LatencyMS, r.P99LatencyMS, r.MaxLatencyMS)
}
