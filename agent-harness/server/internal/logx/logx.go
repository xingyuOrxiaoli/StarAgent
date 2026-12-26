// Package logx provides structured JSON logging for the local runtime.
// Secrets (API keys, bearer tokens, PII) must never be passed as fields.
package logx

import (
	"encoding/json"
	"io"
	"os"
	"sync"
	"time"
)

// Logger writes one JSON object per line with a monotonic timestamp.
type Logger struct {
	mu  sync.Mutex
	out io.Writer
}

// New returns a logger writing to out; out == nil defaults to os.Stdout.
func New(out io.Writer) *Logger {
	if out == nil {
		out = os.Stdout
	}
	return &Logger{out: out}
}

// Log emits a structured entry. Fields are copied into the top-level object.
func (l *Logger) Log(level, msg string, fields map[string]any) {
	entry := map[string]any{
		"ts":    time.Now().UTC().Format(time.RFC3339Nano),
		"level": level,
		"msg":   msg,
	}
	for k, v := range fields {
		if k != "ts" && k != "level" && k != "msg" {
			entry[k] = v
		}
	}
	b, err := json.Marshal(entry)
	if err != nil {
		return
	}
	l.mu.Lock()
	_, _ = l.out.Write(append(b, '\n'))
	l.mu.Unlock()
}

func (l *Logger) Info(msg string, fields map[string]any)  { l.Log("info", msg, fields) }
func (l *Logger) Warn(msg string, fields map[string]any)  { l.Log("warn", msg, fields) }
func (l *Logger) Error(msg string, fields map[string]any) { l.Log("error", msg, fields) }
