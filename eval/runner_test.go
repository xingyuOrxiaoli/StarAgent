package eval

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xingyuOrxiaoli/StarAgent/internal/contract"
	"github.com/xingyuOrxiaoli/StarAgent/internal/executor"
	"github.com/xingyuOrxiaoli/StarAgent/internal/model"
)

type stubModel struct{ result string }

func (s *stubModel) Name() string  { return "stub" }
func (s *stubModel) Route() string { return "remote" }
func (s *stubModel) Chat(ctx context.Context, req model.Request) (model.Response, error) {
	return model.Response{
		Model: "stub", Route: "remote", TokensIn: 100, TokensOut: 40, CostCNY: 0.002,
		ToolCalls: []model.ToolCall{{ID: "c1", Name: "finish", Arguments: `{"result":"` + s.result + `"}`}},
	}, nil
}

type stubExec struct{ snap *contract.PageSnapshot }

func (s *stubExec) Snapshot(ctx context.Context, taskID, sessionID string) (*contract.PageSnapshot, error) {
	return s.snap, nil
}
func (s *stubExec) Act(ctx context.Context, a contract.Action, taskID, sessionID string) (*contract.PageSnapshot, error) {
	return s.snap, nil
}

func resultForCase(c Case) string {
	if c.ExpectCircuitBreak {
		return "触发熔断 MAX_STEPS"
	}
	if c.ExpectAskHuman {
		return "需要人工处理 转人工 NEED_HUMAN"
	}
	parts := make([]string, 0, len(c.ExpectedFields)+len(c.ExpectedFacts))
	for k, v := range c.ExpectedFields {
		parts = append(parts, k+"="+v)
	}
	parts = append(parts, c.ExpectedFacts...)
	return strings.Join(parts, " ")
}

func TestLoadCasesAndRunScorecard(t *testing.T) {
	cases, err := LoadCases("cases.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	if len(cases) != 40 {
		t.Fatalf("expected 40 benchmark cases, got %d", len(cases))
	}
	snap := executor.BuildSnapshot(executor.RawPage{URL: "https://example.test"}, "t", "s")
	factory := func(c Case) (*model.Router, executor.Executor, func()) {
		m := &stubModel{result: resultForCase(c)}
		return model.NewRouter(m, m, "remote_only", nil), &stubExec{snap: snap}, func() {}
	}
	rep, err := Run("test-run", "remote_only", cases, factory, nil)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Total != len(cases) || rep.Passed != len(cases) {
		t.Fatalf("expected full pass with stub model, got %+v", rep)
	}
	if rep.AvgSteps <= 0 || rep.TotalCostCNY <= 0 {
		t.Fatalf("metrics not computed: %+v", rep)
	}
}

type pricedModel struct {
	result  string
	route   string
	costCNY float64
}

func (p *pricedModel) Name() string  { return p.route + "-stub" }
func (p *pricedModel) Route() string { return p.route }
func (p *pricedModel) Chat(ctx context.Context, req model.Request) (model.Response, error) {
	resp := model.Response{
		Model: p.Name(), Route: p.route, TokensIn: 100, TokensOut: 40, CostCNY: p.costCNY,
		ToolCalls: []model.ToolCall{{ID: "c1", Name: "finish", Arguments: `{"result":"` + p.result + `"}`}},
	}
	if req.Role == model.RoleSummarize {
		resp.Content = "页面摘要"
	}
	return resp, nil
}

// Proves the three routing policies actually exercise distinct local/remote channels.
func TestRouterPolicyAB(t *testing.T) {
	cases, err := LoadCases("cases.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	snap := executor.BuildSnapshot(executor.RawPage{URL: "https://example.test", VisibleText: "月费：¥39"}, "t", "s")
	run := func(policy string) Report {
		factory := func(c Case) (*model.Router, executor.Executor, func()) {
			local := &pricedModel{result: resultForCase(c), route: "local", costCNY: 0}
			remote := &pricedModel{result: resultForCase(c), route: "remote", costCNY: 0.002}
			return model.NewRouter(local, remote, policy, nil), &stubExec{snap: snap}, func() {}
		}
		rep, err := Run("ab-"+policy, policy, cases, factory, nil)
		if err != nil {
			t.Fatal(err)
		}
		return rep
	}
	localRep := run("local_only")
	remoteRep := run("remote_only")
	hybridRep := run("hybrid")
	if localRep.TotalCostCNY != 0 || remoteRep.TotalCostCNY <= 0 {
		t.Fatalf("local/remote cost mismatch: local=%v remote=%v", localRep.TotalCostCNY, remoteRep.TotalCostCNY)
	}
	if hybridRep.TotalCostCNY <= 0 || hybridRep.TotalCostCNY >= remoteRep.TotalCostCNY {
		t.Fatalf("hybrid cost should sit between local and remote: hybrid=%v remote=%v", hybridRep.TotalCostCNY, remoteRep.TotalCostCNY)
	}
}

func TestCaseSuiteIntegrity(t *testing.T) {
	cases, err := LoadCases("cases.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	counts := map[string]int{}
	for _, c := range cases {
		if seen[c.ID] {
			t.Fatalf("duplicate case id %s", c.ID)
		}
		seen[c.ID] = true
		counts[c.Category]++
		if c.Fixture == "" {
			t.Fatalf("case %s has no fixture", c.ID)
		}
		if _, err := os.Stat(filepath.Join("..", c.Fixture)); err != nil {
			t.Fatalf("case %s fixture missing: %s", c.ID, c.Fixture)
		}
		if c.ExpectCircuitBreak && c.ExpectAskHuman {
			t.Fatalf("case %s has conflicting expectations", c.ID)
		}
	}
	want := map[string]int{"form_fill": 14, "extract": 10, "exception": 8, "convergence": 8}
	for cat, n := range want {
		if counts[cat] != n {
			t.Fatalf("category %s: expected %d cases, got %d", cat, n, counts[cat])
		}
	}
}
