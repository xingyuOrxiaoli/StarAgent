package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/xingyuOrxiaoli/StarAgent/internal/budget"
	"github.com/xingyuOrxiaoli/StarAgent/internal/contract"
	"github.com/xingyuOrxiaoli/StarAgent/internal/executor"
	"github.com/xingyuOrxiaoli/StarAgent/internal/model"
	"github.com/xingyuOrxiaoli/StarAgent/internal/ratelimit"
	"github.com/xingyuOrxiaoli/StarAgent/internal/store"
	"github.com/xingyuOrxiaoli/StarAgent/internal/tools"
)

var (
	// ErrCancelled signals a cluster-level cancellation observed via persisted status.
	ErrCancelled = errors.New("task cancelled")
	// ErrLeaseLost signals that another replica took over task ownership; the
	// old owner must stop without touching persisted status or the SSE stream.
	ErrLeaseLost = errors.New("task lease lost")
	// ErrWallClock signals that the hard wall-clock deadline fired before completion.
	ErrWallClock = errors.New("MAX_WALL_CLOCK")
)

// Event is pushed to subscribers via SSE. It is progress visualization, not the product output.
type Event struct {
	Type    string `json:"type"` // step | snapshot | result | error
	TaskID  string `json:"task_id"`
	StepSeq int    `json:"step_seq"`
	Phase   string `json:"phase,omitempty"`
	Message string `json:"message,omitempty"`
	Result  string `json:"result,omitempty"`
}

// Emitter delivers events to SSE subscribers; nil is allowed for batch eval.
type Emitter func(Event)

// Loop is a hand-written Planner-Executor-Verifier state machine.
// Control flow (cancel, budget, trace, idempotency) stays explicit rather than hidden in a framework.
type Loop struct {
	Router   *model.Router
	Exec     executor.Executor
	Ledger   budget.LedgerStore
	Limiter  ratelimit.Admission
	Store    store.TaskStore
	Emit     Emitter
	Admitted bool // true when the HTTP layer already holds a PreAdmit lease
	// Owner identifies this replica's lease in cluster mode.
	Owner string
	// StateCheck observes persisted (status, owner) each step as a fallback for
	// missed Pub/Sub cancels and lease takeover by another replica.
	StateCheck func(taskID string) (status, owner string, err error)
}

func (l *Loop) emit(e Event) {
	if l.Emit != nil {
		l.Emit(e)
	}
}

// Run executes one task from start to terminal state (result or circuit break).
// The wall-clock budget is enforced as a context deadline, not just a per-step
// check, so a single slow model or browser call cannot exceed the ceiling.
func (l *Loop) Run(ctx context.Context, req contract.TaskRequest) (out string, runErr error) {
	if req.TaskID == "" {
		return "", fmt.Errorf("task_id required for idempotency")
	}
	if req.Budget.MaxSteps <= 0 {
		req.Budget = contract.DefaultBudget()
	}
	if req.Budget.MaxWallClockSec <= 0 {
		req.Budget.MaxWallClockSec = contract.DefaultBudget().MaxWallClockSec
	}
	ctx, cancelDeadline := context.WithTimeout(ctx, time.Duration(req.Budget.MaxWallClockSec)*time.Second)
	defer cancelDeadline()
	defer func() {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) && runErr != nil && !errors.Is(runErr, ErrWallClock) {
			runErr = fmt.Errorf("%w: %v", ErrWallClock, runErr)
		}
	}()
	if err := l.Ledger.Reserve(req.TaskID, req.Budget); err != nil {
		return "", err
	}
	if !l.Admitted {
		release, admitErr := l.Limiter.PreAdmit(ctx, req.TaskID, 1000)
		if admitErr != nil {
			return "", l.fail(req.TaskID, admitErr)
		}
		defer release()
	}
	if l.Store != nil {
		if err := l.Store.CreateTask(req); err != nil {
			return "", l.fail(req.TaskID, err)
		}
	}

	guard := NewPolicyGuard()
	cb := NewContextBuilder(6000)
	if se, ok := l.Exec.(executor.SessionExecutor); ok {
		rebound, err := se.BindSession(ctx, req.SessionID, req.StartURL)
		if err != nil {
			return "", l.fail(req.TaskID, err)
		}
		if rebound {
			l.emit(Event{Type: "SESSION_REBOUND", TaskID: req.TaskID,
				Message: "session affinity lost; reopened tab at " + req.StartURL})
		}
	}
	snap, err := l.Exec.Snapshot(ctx, req.TaskID, req.SessionID)
	if err != nil {
		return "", l.fail(req.TaskID, err)
	}

	var final string
	badArgs := 0
	// Across lease takeovers, preserve prior trace steps and keep step_seq
	// monotonic so idempotent Charge/AppendStep never collide with old attempts.
	stepSeq := 0
	if l.Store != nil {
		if steps, err := l.Store.Steps(req.TaskID); err == nil {
			stepSeq = len(steps)
		}
	}
	for {
		if err := l.checkLease(req.TaskID); err != nil {
			return "", err
		}
		stepSeq++
		diff := cb.ObserveDiff(snap)
		prompt := cb.Build(req, diff)
		summary, sumResp := l.summarize(ctx, snap)
		if summary != "" {
			prompt += "\n页面关键事实（轻量模型摘要）：" + summary
		}

		mreq := model.Request{
			Role: model.RolePlan,
			Messages: []model.Message{
				{Role: "system", Content: "你是 AgentHarness 的规划执行器。基于结构化页面快照与稳定 ref 决策，输出 tool_calls。不确定或遇到登录/验证码时调用 ask_human。"},
				{Role: "user", Content: prompt},
			},
			Tools: toolSpecsForModel(),
		}
		start := time.Now()
		resp, merr := l.Router.Chat(ctx, mreq)
		if merr != nil {
			return "", l.fail(req.TaskID, merr)
		}
		// A slow model call may finish after another replica took over; re-check
		// ownership before charging, tracing or emitting any step event.
		if err := l.checkLease(req.TaskID); err != nil {
			return "", err
		}
		tokensIn := resp.TokensIn + sumResp.TokensIn
		tokensOut := resp.TokensOut + sumResp.TokensOut
		costCNY := resp.CostCNY + sumResp.CostCNY
		remoteUsed := resp.Route == "remote" || sumResp.Route == "remote"
		charge, cerr := l.Ledger.Charge(req.TaskID, stepSeq, tokensIn, tokensOut, costCNY, remoteUsed)
		if cerr != nil {
			return "", l.fail(req.TaskID, cerr)
		}

		step := contract.StepTrace{
			TaskID: req.TaskID, StepSeq: stepSeq, Phase: "plan",
			SnapshotDigest: snap.StateHash, Decision: resp.Content,
			Model: resp.Model, Route: resp.Route,
			TokensIn: tokensIn, TokensOut: tokensOut, CostCNY: costCNY,
			DurationMS: time.Since(start).Milliseconds(),
		}
		if l.Store != nil {
			_ = l.Store.AppendStep(step)
		}
		l.emit(Event{Type: "step", TaskID: req.TaskID, StepSeq: stepSeq, Phase: "plan",
			Message: fmt.Sprintf("第 %d 步 · %s · token=%d · ¥%.4f", stepSeq, resp.Route, charge.TokensUsed, charge.CostCNY)})

		if charge.Exceeded {
			v := GuardVerdict{Stop: true, Reason: charge.Reason, Action: "circuit_break"}
			final = FinishResult(v, stepSeq)
			break
		}

		// Verifier: empty tool calls means the model produced a terminal text answer.
		if len(resp.ToolCalls) == 0 {
			final = l.verifyResult(resp.Content, stepSeq)
			break
		}

		call := resp.ToolCalls[0]
		args := map[string]any{}
		if err := json.Unmarshal([]byte(call.Arguments), &args); err != nil || args == nil {
			// Malformed model output must never reach the browser or execute an
			// empty action; feed the failure back into context and bound retries.
			cb.AppendFailure("INVALID_TOOL_ARGS: " + call.Name)
			badArgs++
			if badArgs >= 3 {
				final = FinishResult(GuardVerdict{Stop: true, Reason: "INVALID_TOOL_ARGS", Action: "circuit_break"}, stepSeq)
				break
			}
			snap, _ = l.Exec.Snapshot(ctx, req.TaskID, req.SessionID)
			continue
		}
		action := parseAction(call.Name, args)

		// PolicyGuard runs before execution so a bad step never touches the browser.
		v := guard.Check(req, charge, snap, action)
		if v.Stop {
			final = FinishResult(v, stepSeq)
			cb.AppendFailure(v.Reason)
			break
		}

		cb.AppendAction(fmt.Sprintf("%s(%s)", call.Name, call.Arguments))
		next, aerr := l.dispatch(ctx, req, call.Name, args, action)
		if aerr != nil {
			var te *contract.ToolError
			if ok := asToolError(aerr, &te); ok {
				if te.Class == contract.ErrNeedHuman {
					final = FinishResult(GuardVerdict{Stop: true, Reason: "NEED_HUMAN", Action: "human_takeover"}, stepSeq)
					break
				}
				if te.Class == contract.ErrNonRetryable {
					// Protocol/validation errors will never succeed on retry.
					final = FinishResult(GuardVerdict{Stop: true, Reason: te.Code, Action: "circuit_break"}, stepSeq)
					break
				}
			}
			cb.AppendFailure(aerr.Error())
			snap, _ = l.Exec.Snapshot(ctx, req.TaskID, req.SessionID)
			continue
		}
		badArgs = 0
		if next != nil {
			snap = next
		}
		l.emit(Event{Type: "snapshot", TaskID: req.TaskID, StepSeq: stepSeq,
			Message: fmt.Sprintf("url=%s state=%s", snap.URL, snap.StateHash)})

		if call.Name == "finish" {
			final = l.verifyResult(strArg(args, "result"), stepSeq)
			break
		}
	}

	if l.Store != nil {
		_ = l.Store.UpdateTaskStatus(req.TaskID, contract.TaskSucceeded, final)
	}
	_, _ = l.Ledger.Settle(req.TaskID)
	l.emit(Event{Type: "result", TaskID: req.TaskID, Result: final})
	return final, nil
}

func (l *Loop) dispatch(ctx context.Context, req contract.TaskRequest, name string, args map[string]any, action contract.Action) (*contract.PageSnapshot, error) {
	switch name {
	case "observe":
		return l.Exec.Snapshot(ctx, req.TaskID, req.SessionID)
	case "act":
		return l.Exec.Act(ctx, action, req.TaskID, req.SessionID)
	case "search_knowledge":
		return nil, nil
	case "ask_human":
		return nil, &contract.ToolError{Class: contract.ErrNeedHuman, Code: "ASK_HUMAN", Message: strArg(args, "question")}
	case "finish":
		return nil, nil
	default:
		return nil, &contract.ToolError{Class: contract.ErrNonRetryable, Code: "UNKNOWN_TOOL", Message: name}
	}
}

// summarize asks the router's lightweight channel (local in hybrid) to compress
// the visible page text into a few facts. Failure is non-fatal: planning continues.
func (l *Loop) summarize(ctx context.Context, snap *contract.PageSnapshot) (string, model.Response) {
	if snap == nil || strings.TrimSpace(snap.VisibleText) == "" {
		return "", model.Response{}
	}
	text := strings.TrimSpace(snap.VisibleText)
	if len(text) > 1200 {
		text = text[:1200]
	}
	resp, err := l.Router.Chat(ctx, model.Request{
		Role: model.RoleSummarize,
		Messages: []model.Message{
			{Role: "system", Content: "把页面可见文本压缩为不超过5条关键事实，只输出事实，不执行动作。"},
			{Role: "user", Content: text},
		},
	})
	if err != nil {
		return "", model.Response{}
	}
	return strings.TrimSpace(resp.Content), resp
}

// verifyResult is the Verifier's rule-based terminal check.
func (l *Loop) verifyResult(text string, steps int) string {
	if strings.TrimSpace(text) == "" {
		return FinishResult(GuardVerdict{Stop: true, Reason: "EMPTY_RESULT", Action: "circuit_break"}, steps)
	}
	return fmt.Sprintf("任务完成（%d 步）：%s", steps, text)
}

func (l *Loop) checkLease(taskID string) error {
	if l.StateCheck == nil {
		return nil
	}
	status, owner, err := l.StateCheck(taskID)
	if err != nil {
		return nil // transient read failure; cancellation/lease loss is rechecked next step
	}
	if status == contract.TaskCancelled {
		return ErrCancelled
	}
	if l.Owner != "" && owner != "" && owner != l.Owner {
		return ErrLeaseLost
	}
	return nil
}

func (l *Loop) fail(taskID string, err error) error {
	if l.Store != nil {
		_ = l.Store.UpdateTaskStatus(taskID, contract.TaskFailed, err.Error())
	}
	l.emit(Event{Type: "error", TaskID: taskID, Message: err.Error()})
	return err
}

func toolSpecsForModel() []model.ToolSpec {
	var out []model.ToolSpec
	for _, m := range tools.ToolSpecs() {
		out = append(out, model.ToolSpec{
			Name:        m["name"].(string),
			Description: m["description"].(string),
			Parameters:  m["parameters"].(map[string]any),
		})
	}
	return out
}

func parseAction(name string, args map[string]any) contract.Action {
	if name != "act" {
		return contract.Action{}
	}
	return contract.Action{
		Type:           contract.ActionType(strArg(args, "type")),
		Ref:            strArg(args, "ref"),
		Value:          strArg(args, "value"),
		URL:            strArg(args, "url"),
		RequireConfirm: args["require_confirm"] == true,
	}
}

func strArg(args map[string]any, key string) string {
	if v, ok := args[key].(string); ok {
		return v
	}
	return ""
}

func asToolError(err error, target **contract.ToolError) bool {
	return errors.As(err, target)
}
