package eval

import (
	"context"
	"path/filepath"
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

func TestLoadCasesAndRunScorecard(t *testing.T) {
	cases, err := LoadCases(filepath.Join("cases.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if len(cases) < 8 {
		t.Fatalf("expected at least 8 seed cases, got %d", len(cases))
	}
	snap := executor.BuildSnapshot(executor.RawPage{URL: "https://example.test"}, "t", "s")
	factory := func(c Case) (model.Model, executor.Executor, func()) {
		return &stubModel{result: "张三 13800000001 北京 月费 流量 合约期"}, &stubExec{snap: snap}, func() {}
	}
	rep, err := Run("test-run", "remote_only", cases, factory, nil)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Total != len(cases) || rep.Passed == 0 {
		t.Fatalf("unexpected report: %+v", rep)
	}
	if rep.AvgSteps <= 0 || rep.TotalCostCNY <= 0 {
		t.Fatalf("metrics not computed: %+v", rep)
	}
}
