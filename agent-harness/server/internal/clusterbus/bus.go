// Package clusterbus provides Redis Pub/Sub cancellation broadcast and Redis
// Streams SSE event fan-out so any replica can serve a task's event stream.
package clusterbus

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/xingyuOrxiaoli/StarAgent/internal/agent"
)

const maxEventBytes = 16 << 10

// StreamEvent pairs a Redis Stream ID with the decoded Agent Event.
type StreamEvent struct {
	ID    string
	Event agent.Event
}

// Bus is the shared coordination event bus for cluster mode.
type Bus struct {
	client *redis.Client
	prefix string
	maxLen int64
}

// New constructs a Bus with the given key prefix and per-stream max length.
func New(client *redis.Client, prefix string, maxLen int64) *Bus {
	if prefix == "" {
		prefix = "harness"
	}
	if maxLen <= 0 {
		maxLen = 2000
	}
	return &Bus{client: client, prefix: prefix, maxLen: maxLen}
}

func (b *Bus) cancelChannel() string          { return b.prefix + ":cancel" }
func (b *Bus) eventsKey(taskID string) string { return b.prefix + ":events:" + taskID }

// PublishCancel broadcasts a cancel request to every replica.
func (b *Bus) PublishCancel(ctx context.Context, taskID string) error {
	return b.client.Publish(ctx, b.cancelChannel(), taskID).Err()
}

// SubscribeCancel delivers cancel task IDs until ctx is cancelled.
func (b *Bus) SubscribeCancel(ctx context.Context, handle func(taskID string)) error {
	sub := b.client.Subscribe(ctx, b.cancelChannel())
	defer sub.Close()
	ch := sub.Channel()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case msg, ok := <-ch:
			if !ok {
				return errors.New("cancel subscription closed")
			}
			handle(msg.Payload)
		}
	}
}

// AppendEvent publishes one event to the task's stream, clipping oversized text
// so a single payload cannot exhaust Redis memory.
func (b *Bus) AppendEvent(ctx context.Context, taskID string, e agent.Event) (string, error) {
	payload, err := json.Marshal(e)
	if err != nil {
		return "", err
	}
	if len(payload) > maxEventBytes {
		if len(e.Message) > 1000 {
			e.Message = e.Message[:1000] + "..."
		}
		if len(e.Result) > 1000 {
			e.Result = e.Result[:1000] + "..."
		}
		payload, err = json.Marshal(e)
		if err != nil {
			return "", err
		}
		if len(payload) > maxEventBytes {
			e = agent.Event{Type: e.Type, TaskID: e.TaskID, StepSeq: e.StepSeq, Phase: e.Phase, Message: "event truncated"}
			payload, _ = json.Marshal(e)
		}
	}
	return b.client.XAdd(ctx, &redis.XAddArgs{
		Stream: b.eventsKey(taskID),
		MaxLen: b.maxLen,
		Approx: true,
		Values: map[string]any{"type": e.Type, "data": string(payload)},
	}).Result()
}

// Finish appends the terminal "end" marker so SSE subscribers can close cleanly.
func (b *Bus) Finish(ctx context.Context, taskID string) error {
	_, err := b.AppendEvent(ctx, taskID, agent.Event{Type: "end", TaskID: taskID})
	return err
}

// ReadEvents reads new events after fromID ("0-0" replays from the beginning),
// blocking up to block before returning. Callers pass the last returned ID as
// fromID on the next call for Last-Event-ID resume.
func (b *Bus) ReadEvents(ctx context.Context, taskID, fromID string, block time.Duration) ([]StreamEvent, error) {
	if fromID == "" {
		fromID = "0-0"
	}
	streams, err := b.client.XRead(ctx, &redis.XReadArgs{
		Streams: []string{b.eventsKey(taskID), fromID},
		Count:   100,
		Block:   block,
	}).Result()
	if err != nil {
		return nil, err
	}
	var out []StreamEvent
	for _, stream := range streams {
		for _, msg := range stream.Messages {
			raw, _ := msg.Values["data"].(string)
			var e agent.Event
			if err := json.Unmarshal([]byte(raw), &e); err != nil {
				return out, err
			}
			out = append(out, StreamEvent{ID: msg.ID, Event: e})
		}
	}
	return out, nil
}

// StreamExists reports whether any event has been published for a task.
func (b *Bus) StreamExists(ctx context.Context, taskID string) (bool, error) {
	n, err := b.client.XLen(ctx, b.eventsKey(taskID)).Result()
	return n > 0, err
}

func (b *Bus) Ping(ctx context.Context) error { return b.client.Ping(ctx).Err() }

func (b *Bus) Close() error { return b.client.Close() }
