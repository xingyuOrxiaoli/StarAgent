package agent

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/xingyuOrxiaoli/StarAgent/internal/budget"
	"github.com/xingyuOrxiaoli/StarAgent/internal/contract"
	"github.com/xingyuOrxiaoli/StarAgent/internal/executor"
	"github.com/xingyuOrxiaoli/StarAgent/internal/model"
	"github.com/xingyuOrxiaoli/StarAgent/internal/ratelimit"
	"github.com/xingyuOrxiaoli/StarAgent/internal/store"
)

type stubExecutor struct{ snap *contract.PageSnapshot }

func (s *stubExecutor) Snapshot(ctx context.Context, taskID, sessionID string) (*contract.PageSnapshot, error) {
	return s.snap, nil
}
func (s *stubExecutor) Act(ctx context.Context, a contract.Action, taskID, sessionID string) (*contract.PageSnapshot, error) {
	return s.snap, nil
}

type stubModel struct {
	calls []model.ToolCall
	idx   int
}

func (s *stubModel) Name() string  { return "stub" }
func (s *stubModel) Route() string { return "remote" }
func (s *stubModel) Chat(ctx context.Context, req model.Request) (model.Response, error) {
	call := s.calls[0]
	if s.idx < len(s.calls) {
		call = s.calls[s.idx]
	}
	s.idx++
	return ResponseWith(call), nil
}

func ResponseWith(call model.ToolCall) model.Response {
	return model.Response{Model: "stub", Route: "remote", TokensIn: 100, TokensOut: 50, ToolCalls: []model.ToolCall{call}, CostCNY: 0.001}
}

func TestContextDiffAndCompaction(t *testing.T) {
	cb := NewContextBuilder(300)
	raw := executor.RawPage{URL: "https://example.test", Elements: []executor.RawElement{
		{DOMPath: "input#a", Role: "textbox", Name: "姓名", Interactive: true},
	}}
	snap := executor.BuildSnapshot(raw, "t1", "s1")
	d1 := cb.ObserveDiff(snap)
	if d1 == "" {
		t.Fatal("first diff must be non-empty")
	}
	if d2 := cb.ObserveDiff(snap); d2 != "" {
		t.Fatal("unchanged state must produce empty diff")
	}
	for i := 0; i < 10; i++ {
		cb.AppendAction("act(click)")
		cb.AppendFact("fact-" + string(rune('a'+i)))
	}
	task := contract.TaskRequest{Instruction: "填写表单"}
	prompt := cb.Build(task, d1)
	if len(prompt) > 300+len(d1) {
		t.Fatalf("prompt exceeded ceiling: %d", len(prompt))
	}
	if cb.SummaryText == "" {
		t.Fatal("expected compaction summary")
	}
}

func TestPolicyGuardBudgetsAndLoops(t *testing.T) {
	task := contract.TaskRequest{Budget: contract.BudgetSpec{MaxSteps: 3, MaxTokens: 1000, MaxWallClockSec: 60, MaxCostCNY: 0.5}}
	g := NewPolicyGuard()
	v := g.Check(task, budget.ChargeResult{Steps: 3}, nil, contract.Action{Type: contract.ActionObserve})
	if !v.Stop || v.Reason != "MAX_STEPS" {
		t.Fatalf("expected MAX_STEPS, got %+v", v)
	}
	v = g.Check(task, budget.ChargeResult{Steps: 1}, nil, contract.Action{Type: contract.ActionClick, Ref: "r1", RequireConfirm: true})
	if !v.Stop || v.Action != "human_takeover" {
		t.Fatalf("expected human takeover, got %+v", v)
	}
	g2 := NewPolicyGuard()
	for i := 0; i < 3; i++ {
		v = g2.Check(task, budget.ChargeResult{Steps: 1}, nil, contract.Action{Type: contract.ActionClick, Ref: "r1"})
	}
	if !v.Stop || v.Reason != "REPEATED_ACTION_LOOP" {
		t.Fatalf("expected repeated action loop detection, got %+v", v)
	}
}

func TestLoopFinishWithVerifier(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	raw := executor.RawPage{URL: "https://example.test/form", Elements: []executor.RawElement{
		{DOMPath: "input#name", Role: "textbox", Name: "姓名", Interactive: true},
	}}
	snap := executor.BuildSnapshot(raw, "t1", "s1")
	m := &stubModel{calls: []model.ToolCall{{
		ID: "c1", Name: "finish", Arguments: `{"result":"已填好姓名"}`,
	}}}
	ledger := budget.NewLedger(100000, 10)
	loop := &Loop{
		Router:  model.NewRouter(m, nil, "remote_only", ledger),
		Exec:    &stubExecutor{snap: snap},
		Ledger:  ledger,
		Limiter: ratelimit.New(600, 600000, 2),
		Store:   st,
	}
	req := contract.TaskRequest{TaskID: "t1", SessionID: "s1", Instruction: "填写姓名", Budget: contract.DefaultBudget()}
	out, err := loop.Run(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if out == "" || !contains(out, "任务完成") {
		t.Fatalf("unexpected result: %s", out)
	}
	steps, err := st.Steps("t1")
	if err != nil || len(steps) != 1 {
		t.Fatalf("expected 1 trace step, got %d err=%v", len(steps), err)
	}
}

type reboundExecutor struct {
	stubExecutor
	rebound bool
	bound   bool
}

func (e *reboundExecutor) BindSession(ctx context.Context, sessionID, startURL string) (bool, error) {
	e.bound = true
	return e.rebound, nil
}
func (e *reboundExecutor) ReleaseSession(sessionID string)    {}
func (e *reboundExecutor) SessionBound(sessionID string) bool { return e.bound }

func TestLoopEmitsSessionRebound(t *testing.T) {
	snap := executor.BuildSnapshot(executor.RawPage{URL: "https://example.test"}, "t-rebind", "s1")
	exec := &reboundExecutor{stubExecutor: stubExecutor{snap: snap}, rebound: true}
	ledger := budget.NewLedger(100000, 10)
	var events []Event
	loop := &Loop{
		Router: model.NewRouter(&stubModel{calls: []model.ToolCall{{
			ID: "c1", Name: "finish", Arguments: `{"result":"重绑后完成"}`,
		}}}, nil, "remote_only", ledger),
		Exec:    exec,
		Ledger:  ledger,
		Limiter: ratelimit.New(600, 600000, 2),
		Emit:    func(e Event) { events = append(events, e) },
	}
	req := contract.TaskRequest{TaskID: "t-rebind", SessionID: "s1", StartURL: "https://example.test",
		Instruction: "重新绑定会话", Budget: contract.DefaultBudget()}
	if _, err := loop.Run(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if !exec.bound {
		t.Fatal("BindSession must be called before observation")
	}
	found := false
	for _, e := range events {
		if e.Type == "SESSION_REBOUND" && e.TaskID == "t-rebind" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected SESSION_REBOUND event, got %+v", events)
	}
}

func contains(s, sub string) bool {
	return len(s) >= len(sub) && (func() bool {
		for i := 0; i+len(sub) <= len(s); i++ {
			if s[i:i+len(sub)] == sub {
				return true
			}
		}
		return false
	})()
}
