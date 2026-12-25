package model

import (
	"context"
	"errors"
	"testing"
)

type stubModel struct {
	name  string
	route string
	err   error
}

func (s *stubModel) Name() string  { return s.name }
func (s *stubModel) Route() string { return s.route }
func (s *stubModel) Chat(ctx context.Context, req Request) (Response, error) {
	if s.err != nil {
		return Response{}, s.err
	}
	return Response{Model: s.name, Route: s.route, Content: "ok"}, nil
}

type stubBudget struct{ exhausted bool }

func (b *stubBudget) RemoteExhausted() bool { return b.exhausted }

func TestRouterPrivacyWinsOverPolicy(t *testing.T) {
	local := &stubModel{name: "qwen3b", route: "local"}
	remote := &stubModel{name: "deepseek", route: "remote"}
	r := NewRouter(local, remote, "remote_only", nil)
	got, forced := r.Decide(Request{Role: RolePlan, ContainsPII: true})
	if got != local || !forced {
		t.Fatalf("privacy must force local, got %v forced=%v", got, forced)
	}
}

func TestRouterRoleSplitInHybrid(t *testing.T) {
	local := &stubModel{route: "local"}
	remote := &stubModel{route: "remote"}
	r := NewRouter(local, remote, "hybrid", &stubBudget{})
	if got, _ := r.Decide(Request{Role: RoleFieldMatch}); got != local {
		t.Fatal("field_match should route local")
	}
	if got, _ := r.Decide(Request{Role: RoleSummarize}); got != local {
		t.Fatal("summarize should route local")
	}
	if got, _ := r.Decide(Request{Role: RolePlan}); got != remote {
		t.Fatal("plan should route remote")
	}
	if got, _ := r.Decide(Request{Role: RoleVerify}); got != remote {
		t.Fatal("verify should route remote")
	}
}

func TestRouterBudgetBackoff(t *testing.T) {
	local := &stubModel{route: "local"}
	remote := &stubModel{route: "remote"}
	r := NewRouter(local, remote, "hybrid", &stubBudget{exhausted: true})
	if got, _ := r.Decide(Request{Role: RolePlan}); got != local {
		t.Fatal("remote budget exhausted should back off to local")
	}
}

func TestRouterFallbackDegraded(t *testing.T) {
	local := &stubModel{route: "local"}
	remote := &stubModel{route: "remote", err: errors.New("429 rate limited")}
	r := NewRouter(local, remote, "hybrid", &stubBudget{})
	resp, err := r.Chat(context.Background(), Request{Role: RolePlan})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Route != "local" || !resp.Degraded {
		t.Fatalf("expected degraded local fallback, got %+v", resp)
	}
}

func TestRouterEscalateLocalParseFailure(t *testing.T) {
	local := &stubModel{route: "local", err: ErrLocalParseFailed}
	remote := &stubModel{route: "remote"}
	r := NewRouter(local, remote, "hybrid", &stubBudget{})
	resp, err := r.Chat(context.Background(), Request{Role: RoleSummarize})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Route != "remote" {
		t.Fatalf("expected remote escalation, got %+v", resp)
	}
}

func TestRouterPrivacyFallbackBlocked(t *testing.T) {
	local := &stubModel{route: "local", err: ErrLocalParseFailed}
	remote := &stubModel{route: "remote"}
	r := NewRouter(local, remote, "hybrid", &stubBudget{})
	if _, err := r.Chat(context.Background(), Request{Role: RoleFieldMatch, ContainsPII: true}); err == nil {
		t.Fatal("privacy-locked call must not fall back to remote")
	}
}
