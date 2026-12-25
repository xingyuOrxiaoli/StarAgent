package model

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func okCompletion(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}],"usage":{"prompt_tokens":10,"completion_tokens":5}}`))
}

func TestOpenAIClientRetriesTransient503(t *testing.T) {
	var hits atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		okCompletion(w)
	}))
	defer ts.Close()

	c := NewOpenAIClient(ts.URL, "key", "stub-model", "remote")
	c.Retry.BaseDelay = 10 * time.Millisecond
	resp, err := c.Chat(context.Background(), Request{Role: RolePlan})
	if err != nil {
		t.Fatal(err)
	}
	if hits.Load() != 2 || resp.Content != "ok" || resp.TokensIn != 10 {
		t.Fatalf("expected retry then success, got hits=%d resp=%+v", hits.Load(), resp)
	}
}

func TestOpenAIClientHonorsRetryAfter(t *testing.T) {
	var hits atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		okCompletion(w)
	}))
	defer ts.Close()

	c := NewOpenAIClient(ts.URL, "key", "stub-model", "remote")
	start := time.Now()
	if _, err := c.Chat(context.Background(), Request{Role: RolePlan}); err != nil {
		t.Fatal(err)
	}
	if hits.Load() != 2 || time.Since(start) < 900*time.Millisecond {
		t.Fatalf("expected Retry-After wait then success, hits=%d elapsed=%v", hits.Load(), time.Since(start))
	}
}

func TestOpenAIClientDoesNotRetryBadRequest(t *testing.T) {
	var hits atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"bad request"}`))
	}))
	defer ts.Close()

	c := NewOpenAIClient(ts.URL, "key", "stub-model", "remote")
	if _, err := c.Chat(context.Background(), Request{Role: RolePlan}); err == nil {
		t.Fatal("expected 400 error")
	}
	if hits.Load() != 1 {
		t.Fatalf("4xx must not be retried, got %d hits", hits.Load())
	}
}

func TestOpenAIClientDoesNotRetryParseFailure(t *testing.T) {
	var hits atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte(`not-json`))
	}))
	defer ts.Close()

	c := NewOpenAIClient(ts.URL, "key", "bad-json-model", "local")
	_, err := c.Chat(context.Background(), Request{Role: RolePlan})
	if !errors.Is(err, ErrLocalParseFailed) {
		t.Fatalf("expected ErrLocalParseFailed, got %v", err)
	}
	if hits.Load() != 1 {
		t.Fatalf("parse failure must escalate to router immediately, got %d hits", hits.Load())
	}
}

func TestOpenAIClientCancelDuringBackoff(t *testing.T) {
	var hits atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer ts.Close()

	c := NewOpenAIClient(ts.URL, "key", "stub-model", "remote")
	c.Retry.BaseDelay = 3 * time.Second
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := c.Chat(ctx, Request{Role: RolePlan})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected context deadline, got %v", err)
	}
	if hits.Load() != 1 || time.Since(start) > 500*time.Millisecond {
		t.Fatalf("backoff must abort on cancel: hits=%d elapsed=%v", hits.Load(), time.Since(start))
	}
}

func TestRetryableClassification(t *testing.T) {
	cases := []struct {
		err  error
		want bool
	}{
		{&upstreamError{status: http.StatusTooManyRequests, msg: "429"}, true},
		{&upstreamError{status: http.StatusBadGateway, msg: "502"}, true},
		{&upstreamError{status: http.StatusUnauthorized, msg: "401"}, false},
		{fmt.Errorf("dial tcp: connection refused"), true},
		{context.Canceled, false},
		{fmt.Errorf("%w: bad json", ErrLocalParseFailed), false},
	}
	for _, tc := range cases {
		if got := retryable(tc.err); got != tc.want {
			t.Fatalf("retryable(%v)=%v, want %v", tc.err, got, tc.want)
		}
	}
}
