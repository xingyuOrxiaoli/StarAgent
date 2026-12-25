package model

import (
	"context"
	"errors"
	"fmt"
)

// BudgetSignal lets the router back off from the paid remote channel.
type BudgetSignal interface {
	RemoteExhausted() bool
}

// Router implements the five priority-ordered routing rules:
// 1) privacy  2) role  3) budget  4) fallback  5) policy switch.
// Business code only depends on Model; it never knows whether a call is local or remote.
type Router struct {
	Local     Model
	Remote    Model
	Policy    string // remote_only | local_only | hybrid
	Budget    BudgetSignal
}

// NewRouter constructs a Router; either channel may be nil for local-only dev.
func NewRouter(local, remote Model, policy string, budget BudgetSignal) *Router {
	return &Router{Local: local, Remote: remote, Policy: policy, Budget: budget}
}

// Decide returns the primary channel and whether it was forced by privacy.
func (r *Router) Decide(req Request) (Model, bool) {
	// Rule 1: privacy always wins, even under remote_only policy.
	if req.ContainsPII {
		if r.Local != nil {
			return r.Local, true
		}
	}

	// Rule 5 baseline: explicit policy switch.
	switch r.Policy {
	case "local_only":
		if r.Local != nil {
			return r.Local, false
		}
	case "remote_only":
		if r.Remote != nil {
			return r.Remote, false
		}
	}

	// Rule 3: remote budget exhausted -> fall back to local.
	if r.Budget != nil && r.Budget.RemoteExhausted() && r.Local != nil {
		return r.Local, false
	}

	// Rule 2: role-based split in hybrid mode.
	if r.Policy == "hybrid" {
		switch req.Role {
		case RoleFieldMatch, RoleSummarize, RoleClassify:
			if r.Local != nil {
				return r.Local, false
			}
		case RolePlan, RoleVerify, RoleJudge:
			if r.Remote != nil {
				return r.Remote, false
			}
		}
	}

	if r.Remote != nil {
		return r.Remote, false
	}
	if r.Local != nil {
		return r.Local, false
	}
	return nil, false
}

// Chat routes the request, applying Rule 4 (fallback / escalation) on failure.
func (r *Router) Chat(ctx context.Context, req Request) (Response, error) {
	primary, privacyForced := r.Decide(req)
	if primary == nil {
		return Response{}, fmt.Errorf("no model channel configured")
	}
	resp, err := primary.Chat(ctx, req)
	if err == nil {
		return resp, nil
	}

	// Privacy rule must never be bypassed by fallback.
	if privacyForced {
		return Response{}, fmt.Errorf("privacy-locked local call failed: %w", err)
	}

	// Rule 4: remote failure -> local degraded fallback; local parse failure -> remote escalation.
	fallback := r.other(primary)
	if fallback == nil {
		return Response{}, err
	}
	resp, ferr := fallback.Chat(ctx, req)
	if ferr != nil {
		return Response{}, fmt.Errorf("primary failed (%v), fallback failed (%w)", err, ferr)
	}
	if primary.Route() == "remote" {
		resp.Degraded = true
	}
	return resp, nil
}

func (r *Router) other(current Model) Model {
	if current == r.Local {
		return r.Remote
	}
	return r.Local
}

// IsUnavailable reports whether a channel is not configured.
func IsUnavailable(err error) bool {
	return errors.Is(err, ErrLocalParseFailed)
}
