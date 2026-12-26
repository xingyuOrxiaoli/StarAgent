package eval

import (
	"context"
	"strings"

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

// StubResultForCase builds a deterministic final answer satisfying the case's rule assertions.
func StubResultForCase(c Case) string {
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

// StubFactory builds an offline deterministic factory for CI and CLI dry-runs.
func StubFactory(policy string) Factory {
	snap := executor.BuildSnapshot(executor.RawPage{URL: "https://example.test", VisibleText: "离线自检页面"}, "t", "s")
	return func(c Case) (*model.Router, executor.Executor, func()) {
		m := &stubModel{result: StubResultForCase(c)}
		return model.NewRouter(m, m, policy, nil), &stubExec{snap: snap}, func() {}
	}
}
