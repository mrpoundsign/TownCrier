package worker

import (
	"slices"
	"strings"
	"sync"
)

const defaultLogRingCap = 250

// LogRing maintains a bounded, thread-safe circular log buffer for the worker UI.
type LogRing struct {
	mu       sync.Mutex
	maxLines int
	lines    []string
	partial  string
}

// NewLogRing creates a LogRing retaining at most maxLines lines (defaults to 250 when <= 0).
func NewLogRing(maxLines int) *LogRing {
	if maxLines <= 0 {
		maxLines = defaultLogRingCap
	}
	return &LogRing{
		maxLines: maxLines,
		lines:    make([]string, 0, min(maxLines, 64)),
	}
}

// Append adds one or more lines (splitting on newlines) and trims older entries past capacity.
func (r *LogRing) Append(line string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.appendLinesLocked(strings.Split(strings.ReplaceAll(line, "\r\n", "\n"), "\n"), false)
}

// Write implements io.Writer so standard log output can feed the bounded log ring.
func (r *LogRing) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()

	chunk := r.partial + strings.ReplaceAll(string(p), "\r\n", "\n")
	parts := strings.Split(chunk, "\n")
	if len(parts) > 0 {
		r.partial = parts[len(parts)-1]
		r.appendLinesLocked(parts[:len(parts)-1], true)
	}
	return len(p), nil
}

func (r *LogRing) appendLinesLocked(items []string, skipEmpty bool) {
	for _, item := range items {
		trimmed := strings.TrimRight(item, "\r\n")
		if skipEmpty && strings.TrimSpace(trimmed) == "" {
			continue
		}
		if !skipEmpty && strings.TrimSpace(trimmed) == "" && len(items) > 1 {
			continue
		}
		if trimmed == "" {
			continue
		}
		r.lines = append(r.lines, trimmed)
	}
	if len(r.lines) > r.maxLines {
		drop := len(r.lines) - r.maxLines
		copy(r.lines, r.lines[drop:])
		clear(r.lines[len(r.lines)-drop:])
		r.lines = r.lines[:r.maxLines]
	}
}

// Lines returns a snapshot copy of all retained log lines.
func (r *LogRing) Lines() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.lines)
}

// Text joins all retained log lines with newlines (including any unflushed partial line).
func (r *LogRing) Text() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.partial == "" {
		return strings.Join(r.lines, "\n")
	}
	if len(r.lines) == 0 {
		return r.partial
	}
	return strings.Join(r.lines, "\n") + "\n" + r.partial
}

// Clear removes all buffered log lines.
func (r *LogRing) Clear() {
	r.mu.Lock()
	defer r.mu.Unlock()
	clear(r.lines)
	r.lines = r.lines[:0]
	r.partial = ""
}
