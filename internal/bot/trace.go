package bot

import (
	"strings"
	"time"
)

// StepStatus describes the outcome of a single sub-action during a traced test run.
type StepStatus string

const (
	// SensitiveValueMask redacts sensitive variable values in test traces and logs.
	SensitiveValueMask = "••••••••"

	StepStatusOK      StepStatus = "ok"
	StepStatusSkipped StepStatus = "skipped"
	StepStatusWarning StepStatus = "warning"
	StepStatusError   StepStatus = "error"
	StepStatusBreak   StepStatus = "break"
)

// StepTrace captures the execution details and outcome of one sub-action step.
type StepTrace struct {
	Index      int           `json:"index"`
	Depth      int           `json:"depth"`
	ActionName string        `json:"action_name,omitempty"`
	Kind       string        `json:"kind"`
	Summary    string        `json:"summary"`
	Detail     string        `json:"detail,omitempty"`
	Status     StepStatus    `json:"status"`
	Duration   time.Duration `json:"duration"`
}

// VarChange records a variable created, updated, or deleted during a traced test run.
type VarChange struct {
	Scope     string `json:"scope"`
	Key       string `json:"key"`
	Kind      string `json:"kind"`
	Before    string `json:"before"`
	After     string `json:"after"`
	Deleted   bool   `json:"deleted,omitempty"`
	Sensitive bool   `json:"sensitive,omitempty"`
}

func maskSensitiveValue(val string, sensitive bool) string {
	if !sensitive {
		return val
	}
	if strings.TrimSpace(val) == "" {
		return ""
	}
	return SensitiveValueMask
}

// ActionRunResult captures the full step-by-step execution trace and variable mutations of a test run.
type ActionRunResult struct {
	ActionID        string            `json:"action_id"`
	ActionName      string            `json:"action_name"`
	Status          string            `json:"status"` // "completed", "stopped", "disabled", "error", "canceled"
	Error           string            `json:"error,omitempty"`
	StartedAt       time.Time         `json:"started_at"`
	Duration        time.Duration     `json:"duration"`
	InputArgs       map[string]string `json:"input_args,omitempty"`
	Steps           []StepTrace       `json:"steps,omitempty"`
	VarChanges      []VarChange       `json:"var_changes,omitempty"`
	FinalActionVars map[string]string `json:"final_action_vars,omitempty"`
	FinalArgs       map[string]string `json:"final_args,omitempty"`
}

func (st *execState) traceEnabled() bool {
	return st != nil && st.trace != nil
}

func (st *execState) recordStep(kind, summary, detail string, status StepStatus, dur time.Duration) {
	if status == StepStatusError && st != nil {
		st.stepErrored = true
		st.hadError = true
		st.lastStepErr = detail
	}
	if !st.traceEnabled() {
		return
	}
	idx := len(st.trace.Steps) + 1
	st.trace.Steps = append(st.trace.Steps, StepTrace{
		Index:      idx,
		Depth:      st.traceDepth,
		ActionName: st.currentActionName,
		Kind:       kind,
		Summary:    summary,
		Detail:     detail,
		Status:     status,
		Duration:   dur,
	})
}

func (st *execState) recordVarChange(scope, key, kind, before, after string, deleted, sensitive bool) {
	if !st.traceEnabled() {
		return
	}
	if sensitive {
		before = maskSensitiveValue(before, true)
		if !deleted {
			after = maskSensitiveValue(after, true)
		}
	}
	st.trace.VarChanges = append(st.trace.VarChanges, VarChange{
		Scope:     scope,
		Key:       key,
		Kind:      kind,
		Before:    before,
		After:     after,
		Deleted:   deleted,
		Sensitive: sensitive,
	})
}

func truncateTraceDetail(s string, maxRunes int) string {
	clean := strings.TrimSpace(s)
	if maxRunes <= 0 || clean == "" {
		return clean
	}
	runes := []rune(clean)
	if len(runes) <= maxRunes {
		return clean
	}
	return string(runes[:maxRunes]) + "…"
}

func traceActionLabel(name, id string) string {
	if n := strings.TrimSpace(name); n != "" {
		return n
	}
	if id != "" {
		return id
	}
	return "Untitled Action"
}

func resolveVarScope(scope string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(scope)) {
	case "", "global", "global_persistent", "persistent":
		return "global", true
	case "arg", "argument":
		return "arg", true
	case "action", "local", "per_action":
		return "action", true
	case "user", "user_persistent":
		return "user", true
	case "session", "global_ephemeral", "ephemeral":
		return "session", true
	default:
		return strings.ToLower(strings.TrimSpace(scope)), false
	}
}

func traceScopeLabel(scope string) string {
	lbl, ok := resolveVarScope(scope)
	if !ok {
		return "global"
	}
	return lbl
}
