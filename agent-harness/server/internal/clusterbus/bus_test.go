package clusterbus

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/xingyuOrxiaoli/StarAgent/internal/agent"
)

func newTestBus(t *testing.T) (*Bus, *miniredis.Miniredis) {
	t.Helper()
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	return New(client, "test", 10), mr
}

func TestCancelBroadcast(t *testing.T) {
	b, _ := newTestBus(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	got := make(chan string, 1)
	go func() {
		_ = b.SubscribeCancel(ctx, func(id string) { got <- id })
	}()
	// Wait for subscription registration before publishing.
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if n, _ := b.client.PubSubNumSub(ctx, b.cancelChannel()).Result(); len(n) > 0 && n[b.cancelChannel()] > 0 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err := b.PublishCancel(ctx, "t-cancel"); err != nil {
		t.Fatal(err)
	}
	select {
	case id := <-got:
		if id != "t-cancel" {
			t.Fatalf("unexpected cancel payload: %s", id)
		}
	case <-time.After(time.Second):
		t.Fatal("cancel broadcast not received")
	}
}

func TestStreamsAppendResumeAndFinish(t *testing.T) {
	b, _ := newTestBus(t)
	ctx := context.Background()
	for i := 1; i <= 3; i++ {
		if _, err := b.AppendEvent(ctx, "t-stream", agent.Event{
			Type: "step", TaskID: "t-stream", StepSeq: i, Message: "ok",
		}); err != nil {
			t.Fatal(err)
		}
	}
	exists, err := b.StreamExists(ctx, "t-stream")
	if err != nil || !exists {
		t.Fatalf("expected stream to exist: %v", err)
	}
	all, err := b.ReadEvents(ctx, "t-stream", "0-0", 10*time.Millisecond)
	if err != nil || len(all) != 3 {
		t.Fatalf("expected 3 events, got %d err=%v", len(all), err)
	}
	// Last-Event-ID is exclusive: after seeing all[1], only the 3rd event remains.
	resumed, err := b.ReadEvents(ctx, "t-stream", all[1].ID, 10*time.Millisecond)
	if err != nil || len(resumed) != 1 || resumed[0].Event.StepSeq != 3 {
		t.Fatalf("resume failed: %+v err=%v", resumed, err)
	}
	if err := b.Finish(ctx, "t-stream"); err != nil {
		t.Fatal(err)
	}
	tail, err := b.ReadEvents(ctx, "t-stream", resumed[0].ID, 10*time.Millisecond)
	if err != nil || len(tail) != 1 || tail[0].Event.Type != "end" {
		t.Fatalf("expected terminal end event, got %+v err=%v", tail, err)
	}
}

func TestOversizedEventIsClipped(t *testing.T) {
	b, _ := newTestBus(t)
	ctx := context.Background()
	if _, err := b.AppendEvent(ctx, "t-big", agent.Event{
		Type: "result", TaskID: "t-big", Message: strings.Repeat("x", 64<<10),
	}); err != nil {
		t.Fatal(err)
	}
	events, err := b.ReadEvents(ctx, "t-big", "0-0", 10*time.Millisecond)
	if err != nil || len(events) != 1 || len(events[0].Event.Message) > 1100 {
		t.Fatalf("event not clipped: %+v err=%v", events, err)
	}
}
