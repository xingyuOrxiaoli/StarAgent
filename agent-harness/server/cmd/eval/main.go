// Command eval runs the 40-case benchmark suite against local/remote model policies.
// Modes: -stub (offline deterministic), live (real Chromium + OpenAI-compatible models),
// and -compare (print scorecard comparison from SQLite).
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/xingyuOrxiaoli/StarAgent/eval"
	"github.com/xingyuOrxiaoli/StarAgent/internal/config"
	"github.com/xingyuOrxiaoli/StarAgent/internal/contract"
	"github.com/xingyuOrxiaoli/StarAgent/internal/executor"
	"github.com/xingyuOrxiaoli/StarAgent/internal/model"
	"github.com/xingyuOrxiaoli/StarAgent/internal/store"
)

func main() {
	casesPath := flag.String("cases", "eval/cases.jsonl", "path to JSONL benchmark cases")
	policy := flag.String("policy", "hybrid", "remote_only | local_only | hybrid")
	runID := flag.String("run-id", "", "scorecard run id (default eval-<policy>-<timestamp>)")
	dbPath := flag.String("db", "./data/harness.db", "SQLite path for scorecard persistence; empty to disable")
	configPath := flag.String("config", "configs/local.yaml", "optional local YAML config")
	stub := flag.Bool("stub", false, "offline deterministic self-check without Chromium or API keys")
	compare := flag.String("compare", "", "comma-separated run ids to print a comparison table and exit")
	out := flag.String("out", "", "optional JSON report output path")
	flag.Parse()

	if err := run(*casesPath, *policy, *runID, *dbPath, *configPath, *stub, *compare, *out); err != nil {
		fmt.Fprintln(os.Stderr, "eval error:", err)
		os.Exit(1)
	}
}

func run(casesPath, policy, runID, dbPath, configPath string, stub bool, compare, out string) error {
	switch policy {
	case "remote_only", "local_only", "hybrid":
	default:
		return fmt.Errorf("unknown policy %q", policy)
	}

	if compare != "" {
		st, err := store.Open(dbPath)
		if err != nil {
			return err
		}
		defer st.Close()
		return printComparison(st, strings.Split(compare, ","))
	}

	cases, err := eval.LoadCases(casesPath)
	if err != nil {
		return err
	}
	if runID == "" {
		runID = fmt.Sprintf("eval-%s-%s", policy, time.Now().Format("20060102-150405"))
	}

	var st *store.Store
	if dbPath != "" {
		st, err = store.Open(dbPath)
		if err != nil {
			return err
		}
		defer st.Close()
	}

	var factory eval.Factory
	var cleanupAll func()
	if stub {
		factory = eval.StubFactory(policy)
		cleanupAll = func() {}
	} else {
		factory, cleanupAll, err = liveFactory(configPath, policy)
		if err != nil {
			return err
		}
	}
	defer cleanupAll()

	rep, err := eval.Run(runID, policy, cases, factory, st)
	if err != nil {
		return err
	}
	b, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		return err
	}
	if out != "" {
		if err := os.WriteFile(out, b, 0644); err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "report written to %s\n", out)
	}
	fmt.Println(string(b))
	fmt.Fprintf(os.Stderr, "[%s] policy=%s passed=%d/%d rate=%.1f%% avg_steps=%.1f avg_tokens=%.0f cost=¥%.4f circuit=%.1f%% p95=%dms\n",
		rep.RunID, rep.Policy, rep.Passed, rep.Total, rep.SuccessRate*100,
		rep.AvgSteps, rep.AvgTokens, rep.TotalCostCNY, rep.CircuitBreakRate*100, rep.P95DurationMS)
	return nil
}

func liveFactory(configPath, policy string) (eval.Factory, func(), error) {
	cfg, err := config.Load(configPath)
	if err != nil {
		return nil, nil, err
	}
	cfg.Model.Policy = policy
	local := model.NewOpenAIClient(cfg.Model.Local.BaseURL, cfg.Model.Local.APIKey, cfg.Model.Local.Model, "local")
	var remote model.Model
	if cfg.Model.Remote.APIKey != "" {
		remote = model.NewOpenAIClient(cfg.Model.Remote.BaseURL, cfg.Model.Remote.APIKey, cfg.Model.Remote.Model, "remote")
	}
	if policy == "remote_only" && remote == nil {
		return nil, nil, fmt.Errorf("REMOTE_API_KEY is required for remote_only policy")
	}
	pool, err := executor.NewPool(1)
	if err != nil {
		return nil, nil, fmt.Errorf("launch headless Chromium: %w", err)
	}
	factory := func(c eval.Case) (*model.Router, executor.Executor, func()) {
		fx := &fixtureExec{inner: pool, fileURL: fixtureURL(c.Fixture)}
		return model.NewRouter(local, remote, policy, nil), fx, func() {}
	}
	return factory, pool.Close, nil
}

func fixtureURL(path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = path
	}
	return (&url.URL{Scheme: "file", Path: filepath.ToSlash(abs)}).String()
}

type fixtureExec struct {
	inner   executor.Executor
	fileURL string
	once    sync.Once
	navErr  error
}

func (f *fixtureExec) ensure(ctx context.Context, taskID, sessionID string) error {
	f.once.Do(func() {
		_, f.navErr = f.inner.Act(ctx, contract.Action{Type: contract.ActionGoto, URL: f.fileURL}, taskID, sessionID)
	})
	return f.navErr
}

func (f *fixtureExec) Snapshot(ctx context.Context, taskID, sessionID string) (*contract.PageSnapshot, error) {
	if err := f.ensure(ctx, taskID, sessionID); err != nil {
		return nil, err
	}
	return f.inner.Snapshot(ctx, taskID, sessionID)
}

func (f *fixtureExec) Act(ctx context.Context, a contract.Action, taskID, sessionID string) (*contract.PageSnapshot, error) {
	if err := f.ensure(ctx, taskID, sessionID); err != nil {
		return nil, err
	}
	return f.inner.Act(ctx, a, taskID, sessionID)
}

func printComparison(st *store.Store, runIDs []string) error {
	fmt.Println("run_id | policy | passed | rate | avg_steps | avg_tokens | cost | circuit | p95_ms")
	fmt.Println("---|---|---|---|---|---|---|---|---")
	for _, id := range runIDs {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		raw, err := st.GetEvalRun(id)
		if err != nil {
			return fmt.Errorf("run %s: %w", id, err)
		}
		var rep eval.Report
		if err := json.Unmarshal([]byte(raw), &rep); err != nil {
			return fmt.Errorf("decode run %s: %w", id, err)
		}
		fmt.Printf("%s | %s | %d/%d | %.1f%% | %.1f | %.0f | ¥%.4f | %.1f%% | %d\n",
			rep.RunID, rep.Policy, rep.Passed, rep.Total, rep.SuccessRate*100,
			rep.AvgSteps, rep.AvgTokens, rep.TotalCostCNY, rep.CircuitBreakRate*100, rep.P95DurationMS)
	}
	return nil
}
