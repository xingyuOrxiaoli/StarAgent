// Package tools exposes the Agent's closed tool set over MCP (mcp-go).
// Uniform error contract: RETRYABLE / NON_RETRYABLE / NEED_HUMAN.
package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"github.com/xingyuOrxiaoli/StarAgent/internal/contract"
)

// Handler is implemented by the Agent runtime; tools never touch the browser directly.
type Handler interface {
	Observe(ctx context.Context, taskID, sessionID string) (*contract.PageSnapshot, error)
	Act(ctx context.Context, taskID, sessionID string, action contract.Action) (*contract.PageSnapshot, error)
	SearchKnowledge(ctx context.Context, query string) (string, error)
	AskHuman(ctx context.Context, question string) (string, error)
	Finish(ctx context.Context, result string) error
}

// ToolNames is the closed set exposed to the model.
var ToolNames = []string{"observe", "act", "search_knowledge", "ask_human", "finish"}

// ToolSpecs returns OpenAI-compatible function schemas derived from the MCP tool set.
func ToolSpecs() []map[string]any {
	const raw = `[
  {
    "name": "observe",
    "description": "采集当前页面结构化快照，返回带稳定 ref 的元素列表；每次动作后必须重新 observe 校验",
    "parameters": {"type":"object","properties":{"task_id":{"type":"string"},"session_id":{"type":"string"}},"required":["task_id","session_id"]}
  },
  {
    "name": "act",
    "description": "按元素 ref 执行 click/fill/select/scroll/goto；禁止使用坐标；高危动作需人工确认",
    "parameters": {"type":"object","properties":{
      "task_id":{"type":"string"},"session_id":{"type":"string"},
      "type":{"type":"string","enum":["click","fill","select","scroll","goto"]},
      "ref":{"type":"string"},"value":{"type":"string"},"url":{"type":"string"},
      "require_confirm":{"type":"boolean"}
    },"required":["task_id","session_id","type"]}
  },
  {
    "name": "search_knowledge",
    "description": "检索任务相关的结构化知识（如字段映射规则），返回带来源的片段",
    "parameters": {"type":"object","properties":{"query":{"type":"string"}},"required":["query"]}
  },
  {
    "name": "ask_human",
    "description": "遇到登录/验证码/缺失信息/高危确认时暂停并转人工，不猜测",
    "parameters": {"type":"object","properties":{"question":{"type":"string"}},"required":["question"]}
  },
  {
    "name": "finish",
    "description": "任务完成或按预算熔断时输出最终结果与失败归因",
    "parameters": {"type":"object","properties":{"result":{"type":"string"}},"required":["result"]}
  }
]`
	var specs []map[string]any
	if err := json.Unmarshal([]byte(raw), &specs); err != nil {
		panic(err)
	}
	return specs
}

// NewMCPServer registers the five tools on an MCP server instance.
func NewMCPServer(h Handler) *server.MCPServer {
	s := server.NewMCPServer("agent-harness", "1.0.0")

	s.AddTool(mcp.NewTool("observe",
		mcp.WithDescription("采集当前页面结构化快照，返回带稳定 ref 的元素列表"),
		mcp.WithString("task_id", mcp.Required()),
		mcp.WithString("session_id", mcp.Required()),
	), func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		snap, err := h.Observe(ctx, req.GetString("task_id", ""), req.GetString("session_id", ""))
		if err != nil {
			return toolErrorResult(err), nil
		}
		return jsonResult(snap)
	})

	s.AddTool(mcp.NewTool("act",
		mcp.WithDescription("按元素 ref 执行动作，禁止坐标定位"),
		mcp.WithString("task_id", mcp.Required()),
		mcp.WithString("session_id", mcp.Required()),
		mcp.WithString("type", mcp.Required()),
		mcp.WithString("ref"), mcp.WithString("value"), mcp.WithString("url"),
		mcp.WithBoolean("require_confirm"),
	), func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		action := contract.Action{
			Type:           contract.ActionType(req.GetString("type", "")),
			Ref:            req.GetString("ref", ""),
			Value:          req.GetString("value", ""),
			URL:            req.GetString("url", ""),
			RequireConfirm: req.GetArguments()["require_confirm"] == true,
		}
		snap, err := h.Act(ctx, req.GetString("task_id", ""), req.GetString("session_id", ""), action)
		if err != nil {
			return toolErrorResult(err), nil
		}
		return jsonResult(snap)
	})

	s.AddTool(mcp.NewTool("search_knowledge",
		mcp.WithDescription("检索结构化知识片段"),
		mcp.WithString("query", mcp.Required()),
	), func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		text, err := h.SearchKnowledge(ctx, req.GetString("query", ""))
		if err != nil {
			return toolErrorResult(err), nil
		}
		return mcp.NewToolResultText(text), nil
	})

	s.AddTool(mcp.NewTool("ask_human",
		mcp.WithDescription("暂停并转人工确认"),
		mcp.WithString("question", mcp.Required()),
	), func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		text, err := h.AskHuman(ctx, req.GetString("question", ""))
		if err != nil {
			return toolErrorResult(err), nil
		}
		return mcp.NewToolResultText(text), nil
	})

	s.AddTool(mcp.NewTool("finish",
		mcp.WithDescription("输出最终结果并结束任务"),
		mcp.WithString("result", mcp.Required()),
	), func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		if err := h.Finish(ctx, req.GetString("result", "")); err != nil {
			return toolErrorResult(err), nil
		}
		return mcp.NewToolResultText("finished"), nil
	})
	return s
}

func jsonResult(v any) (*mcp.CallToolResult, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return toolErrorResult(err), nil
	}
	return mcp.NewToolResultText(string(b)), nil
}

func toolErrorResult(err error) *mcp.CallToolResult {
	cls := contract.ErrNonRetryable
	var te *contract.ToolError
	if ok := asToolError(err, &te); ok {
		cls = te.Class
	}
	return mcp.NewToolResultError(fmt.Sprintf("{\"class\":\"%s\",\"message\":%q}", cls, err.Error()))
}

func asToolError(err error, target **contract.ToolError) bool {
	if e, ok := err.(*contract.ToolError); ok {
		*target = e
		return true
	}
	return strings.Contains(err.Error(), "STALE_REF") || strings.Contains(err.Error(), "timeout")
}
