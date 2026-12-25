// Package contract defines the wire schema shared by server, PC extension and Android WebView.
// All adapters speak PageSnapshot / Action; the server never depends on a specific browser runtime.
package contract

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// PageSnapshot is a structured, scrubbed observation of one page state.
// Only the executor lease holder produces snapshots; other endpoints subscribe to them.
type PageSnapshot struct {
	TaskID       string    `json:"task_id"`
	SessionID    string    `json:"session_id"`
	URL          string    `json:"url"`
	Title        string    `json:"title"`
	Elements     []Element `json:"elements"`
	VisibleText  string    `json:"visible_text"`
	StateHash    string    `json:"state_hash"`
	Truncated    bool      `json:"truncated"`
	PIIScrubbed  bool      `json:"pii_scrubbed"`
	CapturedAt   time.Time `json:"captured_at"`
}

// Element is one interactive or semantic DOM node with a stable ref.
type Element struct {
	Ref         string  `json:"ref"`
	Role        string  `json:"role"`
	Name        string  `json:"name"`
	Tag         string  `json:"tag"`
	Value       string  `json:"value,omitempty"`
	DOMPath     string  `json:"dom_path"`
	Interactive bool    `json:"interactive"`
	Checked     bool    `json:"checked,omitempty"`
	Rect        *Rect   `json:"rect,omitempty"`
}

// Rect is an optional bounding box used only for viewport clipping / fallback.
type Rect struct {
	X int `json:"x"`
	Y int `json:"y"`
	W int `json:"w"`
	H int `json:"h"`
}

// ActionType enumerates the closed set of actions accepted by the executor.
type ActionType string

const (
	ActionObserve  ActionType = "observe"
	ActionClick    ActionType = "click"
	ActionFill     ActionType = "fill"
	ActionSelect   ActionType = "select"
	ActionScroll   ActionType = "scroll"
	ActionGoto     ActionType = "goto"
	ActionAskHuman ActionType = "ask_human"
	ActionFinish   ActionType = "finish"
)

// Action addresses an element by ref, never by screen coordinates.
type Action struct {
	Type           ActionType `json:"type"`
	Ref            string     `json:"ref,omitempty"`
	Value          string     `json:"value,omitempty"`
	URL            string     `json:"url,omitempty"`
	RequireConfirm bool       `json:"require_confirm,omitempty"`
	Reason         string     `json:"reason,omitempty"`
}

// BudgetSpec is the hard ceiling for one task, enforced by PolicyGuard.
type BudgetSpec struct {
	MaxSteps        int     `json:"max_steps"`
	MaxTokens       int     `json:"max_tokens"`
	MaxWallClockSec int     `json:"max_wall_clock_sec"`
	MaxCostCNY      float64 `json:"max_cost_cny"`
}

// DefaultBudget returns the conservative local MVP ceiling.
func DefaultBudget() BudgetSpec {
	return BudgetSpec{
		MaxSteps:        12,
		MaxTokens:       20000,
		MaxWallClockSec: 180,
		MaxCostCNY:      0.50,
	}
}

// TaskRequest starts a task. TaskID is the idempotency key.
type TaskRequest struct {
	TaskID      string     `json:"task_id"`
	SessionID   string     `json:"session_id"`
	Instruction string     `json:"instruction"`
	StartURL    string     `json:"start_url,omitempty"`
	Budget      BudgetSpec `json:"budget"`
	CreatedAt   time.Time  `json:"created_at"`
}

// Task status values persisted in SQLite and exposed by the client control plane.
const (
	TaskCreated   = "created"
	TaskRunning   = "running"
	TaskSucceeded = "succeeded"
	TaskFailed    = "failed"
	TaskCancelled = "cancelled"
)

// TaskRecord is the persisted task view used by status and history endpoints.
type TaskRecord struct {
	TaskID      string    `json:"task_id"`
	SessionID   string    `json:"session_id"`
	Instruction string    `json:"instruction"`
	Status      string    `json:"status"`
	Result      string    `json:"result,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// StepTrace is the atomic replay unit; (task_id, step_seq) is the idempotency key.
type StepTrace struct {
	TaskID         string     `json:"task_id"`
	StepSeq        int        `json:"step_seq"`
	Phase          string     `json:"phase"` // plan | act | observe | reflect | finish
	SnapshotDigest string     `json:"snapshot_digest,omitempty"`
	Decision       string     `json:"decision,omitempty"`
	Action         *Action    `json:"action,omitempty"`
	Model          string     `json:"model,omitempty"`
	Route          string     `json:"route,omitempty"` // remote | local
	TokensIn       int        `json:"tokens_in"`
	TokensOut      int        `json:"tokens_out"`
	CostCNY        float64    `json:"cost_cny"`
	DurationMS     int64      `json:"duration_ms"`
	Error          string     `json:"error,omitempty"`
	CreatedAt      time.Time  `json:"created_at"`
}

// ErrorClass drives retry / fallback / human takeover decisions.
type ErrorClass string

const (
	ErrRetryable    ErrorClass = "RETRYABLE"
	ErrNonRetryable ErrorClass = "NON_RETRYABLE"
	ErrNeedHuman    ErrorClass = "NEED_HUMAN"
)

// ToolError is the uniform error contract returned by every MCP tool.
type ToolError struct {
	Class   ErrorClass `json:"class"`
	Code    string     `json:"code"`
	Message string     `json:"message"`
}

func (e *ToolError) Error() string {
	return fmt.Sprintf("%s/%s: %s", e.Class, e.Code, e.Message)
}

// StableRef computes a deterministic element ref from dom_path + role + name.
// Page re-renders that keep element identity produce the same ref.
func StableRef(domPath, role, name string) string {
	sum := sha256.Sum256([]byte(domPath + "\x00" + role + "\x00" + name))
	return "ref_" + hex.EncodeToString(sum[:6])
}

// StateHash fingerprints the observable page state for no-progress / loop detection.
func StateHash(snapshot *PageSnapshot) string {
	var sb strings.Builder
	sb.WriteString(snapshot.URL)
	sb.WriteByte('|')
	for _, e := range snapshot.Elements {
		if !e.Interactive {
			continue
		}
		sb.WriteString(e.Ref)
		sb.WriteByte('=')
		sb.WriteString(e.Value)
		sb.WriteByte(';')
	}
	sum := sha256.Sum256([]byte(sb.String()))
	return hex.EncodeToString(sum[:12])
}

var (
	phoneRe = regexp.MustCompile(`(?m)(1[3-9]\d{9})`)
	idRe    = regexp.MustCompile(`(?m)(\d{17}[\dXx])`)
	mailRe  = regexp.MustCompile(`(?m)([\w.+-]+)@([\w-]+\.[\w.-]+)`)
	pwdRe   = regexp.MustCompile(`(?i)(password|passwd|pwd|token|secret|api[_-]?key)\s*[:=]\s*\S+`)
)

// ScrubPII redacts common PII from text before it leaves the adapter.
// Credentials are never captured at all; this is a second line of defense.
func ScrubPII(text string) string {
	text = phoneRe.ReplaceAllString(text, "1XXXXXXXXXX")
	text = idRe.ReplaceAllString(text, "XXXXXXXXXXXXXXXXXX")
	text = mailRe.ReplaceAllString(text, "$1@***")
	text = pwdRe.ReplaceAllString(text, "****")
	return text
}

// ValidateAction enforces the closed action set before any execution.
func ValidateAction(a Action) error {
	switch a.Type {
	case ActionClick, ActionFill, ActionSelect:
		if a.Ref == "" {
			return fmt.Errorf("action %s requires ref", a.Type)
		}
	case ActionGoto:
		if a.URL == "" || (!strings.HasPrefix(a.URL, "https://") && !strings.HasPrefix(a.URL, "http://")) {
			return fmt.Errorf("action goto requires http(s) URL")
		}
	case ActionObserve, ActionAskHuman, ActionFinish, ActionScroll:
		// no additional required fields
	default:
		return fmt.Errorf("unknown action type: %s", a.Type)
	}
	return nil
}

// MustJSON is used for compact logging / hashing in tests and diagnostics.
func MustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}
