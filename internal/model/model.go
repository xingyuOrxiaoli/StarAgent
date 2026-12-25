// Package model abstracts local and remote OpenAI-compatible models behind one interface.
package model

import (
	"context"
	"errors"
	"fmt"
)

// Role drives ModelRouter's role-based routing rule.
type Role string

const (
	RolePlan        Role = "plan"         // Planner: task decomposition & tool selection -> remote
	RoleVerify      Role = "verify"       // Verifier: terminal assertion -> remote
	RoleJudge       Role = "judge"        // LLM-as-judge in eval -> remote
	RoleFieldMatch  Role = "field_match"  // field<->ref matching -> local
	RoleSummarize   Role = "summarize"    // DOM diff / context summary -> local
	RoleClassify    Role = "classify"     // failure attribution -> local
)

// Message is a chat message in OpenAI wire format.
type Message struct {
	Role       string `json:"role"`
	Content    string `json:"content"`
	ToolCallID string `json:"tool_call_id,omitempty"`
}

// ToolSpec describes a callable function exposed to the model.
type ToolSpec struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Parameters  map[string]any `json:"parameters"`
}

// ToolCall is a structured function call returned by the model.
type ToolCall struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// Request is a model invocation with role and privacy hints for routing.
type Request struct {
	Role        Role
	ContainsPII bool
	Messages    []Message
	Tools       []ToolSpec
	MaxTokens   int
	JSONMode    bool
}

// Response carries usage and cost so BudgetLedger can settle accurately.
type Response struct {
	Content    string
	ToolCalls  []ToolCall
	Model      string
	Route      string // "remote" | "local"
	TokensIn   int
	TokensOut  int
	CostCNY    float64
	Degraded   bool
}

// Model is the single interface the Agent Loop depends on.
type Model interface {
	Name() string
	Route() string
	Chat(ctx context.Context, req Request) (Response, error)
}

// ErrLocalParseFailed signals local model produced unusable output and should escalate.
var ErrLocalParseFailed = errors.New("local model output parse failed")

// FormatToolCalls renders tool calls for logging / trace decisions.
func FormatToolCalls(calls []ToolCall) string {
	if len(calls) == 0 {
		return "none"
	}
	out := ""
	for _, c := range calls {
		out += fmt.Sprintf("%s(%s); ", c.Name, c.Arguments)
	}
	return out
}
