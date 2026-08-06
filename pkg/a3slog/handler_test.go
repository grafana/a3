// Test overview:
//
// System under test: a3slog Hook that emits structured logs for conversation lifecycle events.
// These tests exercise lifecycle logging, provider metadata, elapsed timing, and default redaction of prompts and streams.
// The suite protects useful operational logs without leaking sensitive request or response content.

package a3slog_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/grafana/a3"
	"github.com/grafana/a3/pkg/a3slog"
)

func TestConversationHooksLogLifecycle(t *testing.T) {
	t.Parallel()

	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{
		ReplaceAttr: dropRecordTime,
	}))
	hooks := a3slog.NewConversationHook(logger)

	var _ a3.Hook = hooks

	bin := buildTestEcho(t)
	c := a3.New(
		a3.WithHook(hooks),
	)
	defer c.Close()

	result, err := c.Ask(context.Background(), a3.Request{
		Provider:    a3.TestEcho,
		CommandPath: bin,
		Prompt:      "hello",
	})
	if err != nil {
		t.Fatal(err)
	}

	records := decodeRecords(t, logs.String())
	assertRecord(t, records, "a3 conversation started", map[string]any{
		"id":       result.ID,
		"provider": string(a3.TestEcho),
		"status":   "running",
	})
	assertRecord(t, records, "a3 conversation activity", map[string]any{
		"id":          result.ID,
		"provider":    string(a3.TestEcho),
		"event_type":  string(a3.EventStdout),
		"event_bytes": float64(len("echo: hello")),
	})
	assertRecord(t, records, "a3 conversation activity", map[string]any{
		"id":         result.ID,
		"provider":   string(a3.TestEcho),
		"event_type": string(a3.EventExit),
	})
	assertRecord(t, records, "a3 conversation finished", map[string]any{
		"id":           result.ID,
		"provider":     string(a3.TestEcho),
		"status":       "succeeded",
		"exit_code":    float64(0),
		"stdout_bytes": float64(len(result.Output)),
		"stderr_bytes": float64(0),
	})
}

func TestConversationHooksDoNotLogPromptOrStreamContentByDefault(t *testing.T) {
	t.Parallel()

	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{
		ReplaceAttr: dropRecordTime,
	}))

	bin := buildTestEcho(t)
	c := a3.New(
		a3.WithHook(a3slog.NewConversationHook(logger)),
	)
	defer c.Close()

	const secret = "classified-token"
	if _, err := c.Ask(context.Background(), a3.Request{
		Provider:    a3.TestEcho,
		CommandPath: bin,
		Prompt:      secret,
	}); err != nil {
		t.Fatal(err)
	}

	if strings.Contains(logs.String(), secret) {
		t.Fatalf("logs contain prompt or stream content: %s", logs.String())
	}
}

func TestConversationHooksLogFinishedTiming(t *testing.T) {
	t.Parallel()

	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{
		ReplaceAttr: dropRecordTime,
	}))
	hooks := a3slog.NewConversationHook(logger)

	started := time.Date(2026, 2, 3, 4, 5, 6, 789123456, time.UTC)
	finished := started.Add(2*time.Second + 345*time.Millisecond)
	hooks(context.Background(), a3.LifecycleEvent{
		Kind: a3.LifecycleFinished,
		Finished: a3.Result{
			ID:         "conversation_timing",
			Provider:   a3.Claude,
			ExitCode:   0,
			ExitOK:     true,
			StartedAt:  started,
			FinishedAt: finished,
			Duration:   finished.Sub(started),
		},
	})

	records := decodeRecords(t, logs.String())
	assertRecord(t, records, "a3 conversation finished", map[string]any{
		"id":          "conversation_timing",
		"provider":    string(a3.Claude),
		"started_at":  started.Format(time.RFC3339Nano),
		"finished_at": finished.Format(time.RFC3339Nano),
		"duration_ms": float64(2345),
	})
}

func TestConversationHooksLogExpectedProviderShutdownAsSucceeded(t *testing.T) {
	t.Parallel()

	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{
		ReplaceAttr: dropRecordTime,
	}))
	hooks := a3slog.NewConversationHook(logger)
	hooks(context.Background(), a3.LifecycleEvent{
		Kind: a3.LifecycleFinished,
		Finished: a3.Result{
			ID:       "conversation_expected_shutdown",
			Provider: a3.Cursor,
			ExitCode: 143,
			ExitOK:   true,
		},
	})

	records := decodeRecords(t, logs.String())
	assertRecord(t, records, "a3 conversation finished", map[string]any{
		"level":     "INFO",
		"status":    "succeeded",
		"exit_code": float64(143),
	})
}

func TestConversationHooksLogUnexpectedZeroExitAsFailed(t *testing.T) {
	t.Parallel()

	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{
		ReplaceAttr: dropRecordTime,
	}))
	hooks := a3slog.NewConversationHook(logger)
	hooks(context.Background(), a3.LifecycleEvent{
		Kind: a3.LifecycleFinished,
		Finished: a3.Result{
			ID:       "conversation_unexpected_exit",
			Provider: a3.Gemini,
			ExitCode: 0,
			ExitOK:   false,
		},
	})

	records := decodeRecords(t, logs.String())
	assertRecord(t, records, "a3 conversation finished", map[string]any{
		"level":     "WARN",
		"status":    "failed",
		"exit_code": float64(0),
	})
}

func dropRecordTime(_ []string, attr slog.Attr) slog.Attr {
	if attr.Key == slog.TimeKey {
		return slog.Attr{}
	}
	return attr
}

func decodeRecords(t *testing.T, data string) []map[string]any {
	t.Helper()

	lines := strings.Split(strings.TrimSpace(data), "\n")
	records := make([]map[string]any, 0, len(lines))
	for _, line := range lines {
		if line == "" {
			continue
		}
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("decode log record %q: %v", line, err)
		}
		records = append(records, record)
	}
	return records
}

func assertRecord(t *testing.T, records []map[string]any, msg string, attrs map[string]any) {
	t.Helper()

	for _, record := range records {
		if record["msg"] != msg {
			continue
		}
		if recordMatches(record, attrs) {
			return
		}
	}
	t.Fatalf("record %q with attrs %#v not found in %#v", msg, attrs, records)
}

func recordMatches(record map[string]any, attrs map[string]any) bool {
	for key, want := range attrs {
		if record[key] != want {
			return false
		}
	}
	return true
}

func buildTestEcho(t *testing.T) string {
	t.Helper()

	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	root := filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
	bin := filepath.Join(t.TempDir(), "a3-testecho")
	cmd := exec.Command("go", "build", "-o", bin, "./cmd/a3-testecho")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GOFLAGS=-buildvcs=false")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("build testecho: %v\n%s", err, out)
	}
	return bin
}
