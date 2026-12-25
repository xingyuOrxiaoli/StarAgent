package tools

import (
	"context"
	"testing"

	"github.com/xingyuOrxiaoli/StarAgent/internal/contract"
)

type stubHandler struct {
	snap *contract.PageSnapshot
}

func (s *stubHandler) Observe(ctx context.Context, taskID, sessionID string) (*contract.PageSnapshot, error) {
	return s.snap, nil
}
func (s *stubHandler) Act(ctx context.Context, taskID, sessionID string, a contract.Action) (*contract.PageSnapshot, error) {
	return s.snap, nil
}
func (s *stubHandler) SearchKnowledge(ctx context.Context, q string) (string, error) { return "doc", nil }
func (s *stubHandler) AskHuman(ctx context.Context, q string) (string, error)        { return "ok", nil }
func (s *stubHandler) Finish(ctx context.Context, r string) error                   { return nil }

func TestToolSpecsCovered(t *testing.T) {
	specs := ToolSpecs()
	if len(specs) != len(ToolNames) {
		t.Fatalf("expected %d tool specs, got %d", len(ToolNames), len(specs))
	}
	seen := map[string]bool{}
	for _, sp := range specs {
		seen[sp["name"].(string)] = true
	}
	for _, name := range ToolNames {
		if !seen[name] {
			t.Fatalf("missing tool spec: %s", name)
		}
	}
}

func TestMCPServerRegisters(t *testing.T) {
	s := NewMCPServer(&stubHandler{snap: &contract.PageSnapshot{TaskID: "t1"}})
	if s == nil {
		t.Fatal("nil MCP server")
	}
}
