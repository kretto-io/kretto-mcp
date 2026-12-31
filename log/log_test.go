package log

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"
)

// TestLogger_JSONFieldsAndComponent checks the log entry contract that log consumers rely on: the
// JSON keys are msg, level and timestamp; the component is attached either by WithComponent or by
// the component argument of a context-aware method (the bound component wins).
func TestLogger_JSONFieldsAndComponent(t *testing.T) {
	var buf bytes.Buffer
	logger := New(Options{Level: "info", Encoding: "json", Writer: &buf})

	logger.WithComponent("tools").WarnwCtx(context.Background(), "", "Tool call failed", "id", "task-1")

	var entry map[string]any
	if err := json.Unmarshal(buf.Bytes(), &entry); err != nil {
		t.Fatalf("log output is not valid JSON: %v (%s)", err, buf.String())
	}
	if entry["msg"] != "Tool call failed" {
		t.Errorf("msg = %v, want %q", entry["msg"], "Tool call failed")
	}
	if entry["level"] != "warn" {
		t.Errorf("level = %v, want %q", entry["level"], "warn")
	}
	if entry["component"] != "tools" {
		t.Errorf("component = %v, want %q", entry["component"], "tools")
	}
	if entry["id"] != "task-1" {
		t.Errorf("id = %v, want %q", entry["id"], "task-1")
	}
	if _, ok := entry["timestamp"]; !ok {
		t.Errorf("timestamp field is missing: %s", buf.String())
	}

	buf.Reset()
	logger.WarnwCtx(context.Background(), "explicit", "Explicit component")
	if err := json.Unmarshal(buf.Bytes(), &entry); err != nil {
		t.Fatalf("log output is not valid JSON: %v (%s)", err, buf.String())
	}
	if entry["component"] != "explicit" {
		t.Errorf("component = %v, want %q", entry["component"], "explicit")
	}
}

// TestLogger_LevelFiltering checks that the configured level filters records as expected and that
// an unknown level falls back to warn — the same tolerant rule as the kretto bootstrap logger, so a
// typo never switches logging off silently.
func TestLogger_LevelFiltering(t *testing.T) {
	cases := []struct {
		name      string
		level     string
		log       func(Logger)
		wantEmpty bool
	}{
		{
			name:      "debug is filtered at info",
			level:     "info",
			log:       func(l Logger) { l.Debugw("debug message") },
			wantEmpty: true,
		},
		{
			name:      "info passes at info",
			level:     "info",
			log:       func(l Logger) { l.Infow("info message") },
			wantEmpty: false,
		},
		{
			name:      "unknown level falls back to warn",
			level:     "bogus",
			log:       func(l Logger) { l.Infow("info message") },
			wantEmpty: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			tc.log(New(Options{Level: tc.level, Encoding: "json", Writer: &buf}))
			if gotEmpty := buf.Len() == 0; gotEmpty != tc.wantEmpty {
				t.Errorf("output empty = %v, want %v (%s)", gotEmpty, tc.wantEmpty, buf.String())
			}
		})
	}
}
