// Package agent implements the Planner-Executor-Verifier state machine,
// context engineering pipeline and convergence policy.
package agent

import (
	"fmt"
	"strings"

	"github.com/xingyuOrxiaoli/StarAgent/internal/contract"
)

// ContextBuilder keeps the model input bounded and fact-preserving.
// It never sends raw HTML; only structured observations and extracted facts.
type ContextBuilder struct {
	MaxChars    int
	Facts       []string
	ActionLog   []string
	FailureLog  []string
	LastHash    string
	SummaryText string
}

// NewContextBuilder creates a builder with a conservative character ceiling.
func NewContextBuilder(maxChars int) *ContextBuilder {
	if maxChars <= 0 {
		maxChars = 6000
	}
	return &ContextBuilder{MaxChars: maxChars}
}

// ObserveDiff produces a compact incremental description instead of repeating full snapshots.
// Returns "" when the interactive page state did not change (no-progress signal).
func (b *ContextBuilder) ObserveDiff(snap *contract.PageSnapshot) string {
	if snap == nil {
		return ""
	}
	if snap.StateHash == b.LastHash {
		return ""
	}
	b.LastHash = snap.StateHash

	var sb strings.Builder
	_, _ = sb.WriteString("URL: " + snap.URL + "\n")
	count := 0
	for _, e := range snap.Elements {
		if !e.Interactive {
			continue
		}
		if count >= 40 {
			break
		}
		fmt.Fprintf(&sb, "[%s] %s '%s' value='%s'\n", e.Ref, e.Role, e.Name, e.Value)
		count++
	}
	if snap.Truncated {
		sb.WriteString("(页面元素已裁剪)\n")
	}
	return sb.String()
}

// AppendFact records a verified structured fact, dropping raw page text.
func (b *ContextBuilder) AppendFact(fact string) {
	b.Facts = append(b.Facts, fact)
}

// AppendAction records one executed action for the decision trail.
func (b *ContextBuilder) AppendAction(action string) {
	b.ActionLog = append(b.ActionLog, action)
}

// AppendFailure records a failure fact so compaction never loses root-cause evidence.
func (b *ContextBuilder) AppendFailure(reason string) {
	b.FailureLog = append(b.FailureLog, reason)
}

// Build assembles the prompt with multi-level summarization when near the ceiling.
// Three categories of facts are always preserved: task state, action trail, failure facts.
func (b *ContextBuilder) Build(task contract.TaskRequest, latestDiff string) string {
	head := "任务：" + task.Instruction + "\n禁止：不输入密码、不自动提交或支付、不确定时调用 ask_human。\n"

	if b.SummaryText != "" {
		head += "历史摘要：" + b.SummaryText + "\n"
	}
	if len(b.Facts) > 0 {
		head += "已确认事实：\n- " + strings.Join(b.Facts, "\n- ") + "\n"
	}
	if len(b.ActionLog) > 0 {
		head += "动作轨迹：\n- " + strings.Join(b.ActionLog, "\n- ") + "\n"
	}
	if len(b.FailureLog) > 0 {
		head += "失败事实：\n- " + strings.Join(b.FailureLog, "\n- ") + "\n"
	}
	prompt := head + "当前页面变化：\n" + latestDiff

	if len(prompt) > b.MaxChars {
		b.compact()
		prompt = b.Build(task, latestDiff)
		if len(prompt) > b.MaxChars {
			prompt = prompt[:b.MaxChars]
		}
	}
	return prompt
}

// compact performs multi-level summarization while preserving decision-critical facts.
func (b *ContextBuilder) compact() {
	var parts []string
	parts = append(parts, fmt.Sprintf("已完成动作 %d 步", len(b.ActionLog)))
	if len(b.ActionLog) > 0 {
		parts = append(parts, "最近动作: "+strings.Join(b.ActionLog[max(0, len(b.ActionLog)-3):], " -> "))
	}
	if len(b.Facts) > 0 {
		parts = append(parts, "已确认事实 "+strings.Join(b.Facts[max(0, len(b.Facts)-5):], " | "))
	}
	if len(b.FailureLog) > 0 {
		parts = append(parts, "失败事实 "+strings.Join(b.FailureLog[max(0, len(b.FailureLog)-3):], " | "))
	}
	b.SummaryText = strings.Join(parts, "；")
	b.ActionLog = nil
	b.Facts = nil
	b.FailureLog = nil
}

func max(a, b int) int {
	if a > b {
		return a
	}
	return b
}
