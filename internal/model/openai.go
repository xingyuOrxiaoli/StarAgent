package model

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// OpenAIClient calls any OpenAI-compatible /chat/completions endpoint.
// Used for both remote APIs (DeepSeek/Qwen/GLM) and local Ollama's /v1 endpoint.
type OpenAIClient struct {
	baseURL   string
	apiKey    string
	modelName string
	route     string
	// PriceCNYPer1MIn / Out are zero for local models (free, but wall-clock cost is tracked).
	PriceCNYPer1MIn  float64
	PriceCNYPer1MOut float64
	http             *http.Client
}

// NewOpenAIClient constructs a client for one channel.
func NewOpenAIClient(baseURL, apiKey, modelName, route string) *OpenAIClient {
	return &OpenAIClient{
		baseURL:   strings.TrimRight(baseURL, "/"),
		apiKey:    apiKey,
		modelName: modelName,
		route:     route,
		http:      &http.Client{Timeout: 90 * time.Second},
	}
}

func (c *OpenAIClient) Name() string  { return c.modelName }
func (c *OpenAIClient) Route() string { return c.route }

type chatRequest struct {
	Model       string          `json:"model"`
	Messages    []Message       `json:"messages"`
	Tools       []ToolSpec      `json:"tools,omitempty"`
	MaxTokens   int             `json:"max_tokens,omitempty"`
	ResponseFmt map[string]string `json:"response_format,omitempty"`
}

type chatResponse struct {
	Choices []struct {
		Message struct {
			Content   string     `json:"content"`
			ToolCalls []ToolCall `json:"tool_calls"`
		} `json:"message"`
	} `json:"choices"`
	Usage struct {
		PromptTokens     int `json:"prompt_tokens"`
		CompletionTokens int `json:"completion_tokens"`
	} `json:"usage"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// Chat performs one non-streaming completion with optional tool calling.
func (c *OpenAIClient) Chat(ctx context.Context, req Request) (Response, error) {
	body := chatRequest{
		Model:     c.modelName,
		Messages:  req.Messages,
		Tools:     req.Tools,
		MaxTokens: req.MaxTokens,
	}
	if req.JSONMode {
		body.ResponseFmt = map[string]string{"type": "json_object"}
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return Response{}, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/chat/completions", bytes.NewReader(raw))
	if err != nil {
		return Response{}, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if c.apiKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+c.apiKey)
	}

	httpResp, err := c.http.Do(httpReq)
	if err != nil {
		return Response{}, fmt.Errorf("%s model request: %w", c.route, err)
	}
	defer httpResp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(httpResp.Body, 4<<20))
	if err != nil {
		return Response{}, err
	}
	if httpResp.StatusCode >= 400 {
		return Response{}, fmt.Errorf("%s model HTTP %d: %s", c.route, httpResp.StatusCode, string(data))
	}
	var parsed chatResponse
	if err := json.Unmarshal(data, &parsed); err != nil {
		return Response{}, fmt.Errorf("%w: %v", ErrLocalParseFailed, err)
	}
	if parsed.Error != nil {
		return Response{}, fmt.Errorf("%s model error: %s", c.route, parsed.Error.Message)
	}
	if len(parsed.Choices) == 0 {
		return Response{}, fmt.Errorf("%w: empty choices", ErrLocalParseFailed)
	}
	msg := parsed.Choices[0].Message
	out := Response{
		Content:   msg.Content,
		ToolCalls: msg.ToolCalls,
		Model:     c.modelName,
		Route:     c.route,
		TokensIn:  parsed.Usage.PromptTokens,
		TokensOut: parsed.Usage.CompletionTokens,
	}
	out.CostCNY = (float64(out.TokensIn)*c.PriceCNYPer1MIn + float64(out.TokensOut)*c.PriceCNYPer1MOut) / 1e6
	return out, nil
}
