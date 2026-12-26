package model

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// RetryPolicy bounds transient upstream failures without hiding protocol errors.
type RetryPolicy struct {
	MaxAttempts int
	BaseDelay   time.Duration
	MaxDelay    time.Duration
}

func defaultRetryPolicy() RetryPolicy {
	return RetryPolicy{MaxAttempts: 3, BaseDelay: 200 * time.Millisecond, MaxDelay: 2 * time.Second}
}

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
	Retry            RetryPolicy
}

// NewOpenAIClient constructs a client for one channel.
func NewOpenAIClient(baseURL, apiKey, modelName, route string) *OpenAIClient {
	return &OpenAIClient{
		baseURL:   strings.TrimRight(baseURL, "/"),
		apiKey:    apiKey,
		modelName: modelName,
		route:     route,
		http:      &http.Client{Timeout: 90 * time.Second},
		Retry:     defaultRetryPolicy(),
	}
}

func (c *OpenAIClient) Name() string  { return c.modelName }
func (c *OpenAIClient) Route() string { return c.route }

type chatRequest struct {
	Model       string            `json:"model"`
	Messages    []Message         `json:"messages"`
	Tools       []ToolSpec        `json:"tools,omitempty"`
	MaxTokens   int               `json:"max_tokens,omitempty"`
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

// Chat performs one completion with bounded exponential backoff on transient failures.
// Parse errors are returned immediately so Router can escalate to the other channel.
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

	attempts := c.Retry.MaxAttempts
	if attempts < 1 {
		attempts = 1
	}
	var lastErr error
	for attempt := 1; attempt <= attempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return Response{}, err
		}
		resp, err := c.doOnce(ctx, raw)
		if err == nil {
			return resp, nil
		}
		lastErr = err
		if attempt == attempts || !retryable(err) || ctx.Err() != nil {
			return Response{}, err
		}
		delay := c.backoff(attempt, err)
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return Response{}, ctx.Err()
		case <-timer.C:
		}
	}
	return Response{}, lastErr
}

func (c *OpenAIClient) doOnce(ctx context.Context, raw []byte) (Response, error) {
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
		return Response{}, err
	}
	defer httpResp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(httpResp.Body, 4<<20))
	if err != nil {
		return Response{}, err
	}
	if httpResp.StatusCode == http.StatusTooManyRequests {
		retryAfter, _ := strconv.Atoi(httpResp.Header.Get("Retry-After"))
		return Response{}, &upstreamError{
			status:     http.StatusTooManyRequests,
			retryAfter: time.Duration(retryAfter) * time.Second,
			msg:        fmt.Sprintf("%s model HTTP 429: %s", c.route, string(data)),
		}
	}
	if httpResp.StatusCode >= 400 {
		return Response{}, &upstreamError{
			status: httpResp.StatusCode,
			msg:    fmt.Sprintf("%s model HTTP %d: %s", c.route, httpResp.StatusCode, string(data)),
		}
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

type upstreamError struct {
	status     int
	retryAfter time.Duration
	msg        string
}

func (e *upstreamError) Error() string { return e.msg }

// retryable covers network failures and transient HTTP status codes only.
// 4xx (except 429) and parse failures are terminal for this channel.
func retryable(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, ErrLocalParseFailed) {
		return false
	}
	var ue *upstreamError
	if errors.As(err, &ue) {
		return ue.status == http.StatusTooManyRequests ||
			ue.status == http.StatusInternalServerError ||
			ue.status == http.StatusBadGateway ||
			ue.status == http.StatusServiceUnavailable ||
			ue.status == http.StatusGatewayTimeout
	}
	return true // transport error
}

// backoff applies exponential delay with ±20% jitter, honoring upstream Retry-After.
func (c *OpenAIClient) backoff(attempt int, err error) time.Duration {
	base := c.Retry.BaseDelay
	if base <= 0 {
		base = 200 * time.Millisecond
	}
	maxDelay := c.Retry.MaxDelay
	if maxDelay <= 0 {
		maxDelay = 2 * time.Second
	}
	d := float64(base) * math.Pow(2, float64(attempt-1))
	d *= 0.8 + rand.Float64()*0.4
	delay := time.Duration(d)
	if delay > maxDelay {
		delay = maxDelay
	}
	var ue *upstreamError
	if errors.As(err, &ue) && ue.retryAfter > 0 {
		if ue.retryAfter > maxDelay {
			return maxDelay
		}
		return ue.retryAfter
	}
	return delay
}
