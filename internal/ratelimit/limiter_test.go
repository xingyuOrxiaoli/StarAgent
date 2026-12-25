package ratelimit

import (
	"context"
	"testing"
)

func TestConcurrencyFastReject(t *testing.T) {
	l := New(600, 60000, 1)
	release, err := l.AcquireTask(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.AcquireTask(context.Background()); err == nil {
		t.Fatal("expected fast rejection when worker pool full")
	}
	release()
	r2, err := l.AcquireTask(context.Background())
	if err != nil {
		t.Fatalf("slot should be reusable after release: %v", err)
	}
	r2()
}

func TestAllowModelCall(t *testing.T) {
	l := New(6000, 600000, 2)
	if err := l.AllowModelCall(context.Background(), 100); err != nil {
		t.Fatal(err)
	}
}
