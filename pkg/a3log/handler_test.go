// Test overview:
//
// System under test: the a3log ProcessHandler that emits structured logs for run lifecycle events.
// These tests exercise lifecycle logging, provider metadata, output-log paths, elapsed timing, and default redaction of prompts and streams.
// The suite protects useful operational logs without leaking sensitive request or response content.

package a3log_test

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

	"github.com/grafana/a3/pkg/a3"
	"github.com/grafana/a3/pkg/a3log"
)

func TestHandlerLogsProcessLifecycle(t *testing.T) {
	t.Parallel()

	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{
		ReplaceAttr: dropRecordTime,
	}))
	handler := a3log.NewHandler(logger)

	var _ a3.ProcessHandler = handler

	bin := buildTestEcho(t)
	c, cleanup := a3.NewClient(
		a3.WithStateDir(t.TempDir()),
		a3.WithHandler(handler),
	)
	defer cleanup()

	result, err := c.Ask(context.Background(), a3.Request{
		Provider:    a3.ProviderTestEcho,
		CommandPath: bin,
		Prompt:      "hello",
	})
	if err != nil {
		t.Fatal(err)
	}

	records := decodeRecords(t, logs.String())
	assertRecord(t, records, "a3 process started", map[string]any{
		"id":       result.ID,
		"provider": string(a3.ProviderTestEcho),
		"status":   "running",
	})
	assertRecord(t, records, "a3 process event", map[string]any{
		"id":          result.ID,
		"provider":    string(a3.ProviderTestEcho),
		"event_type":  string(a3.EventStdout),
		"event_bytes": float64(len("echo: hello")),
	})
	assertRecord(t, records, "a3 process event", map[string]any{
		"id":         result.ID,
		"provider":   string(a3.ProviderTestEcho),
		"event_type": string(a3.EventExit),
	})
	assertRecord(t, records, "a3 process finished", map[string]any{
		"id":           result.ID,
		"provider":     string(a3.ProviderTestEcho),
		"status":       "succeeded",
		"exit_code":    float64(0),
		"stdout_bytes": float64(len(result.Output)),
		"stderr_bytes": float64(0),
	})
}

func TestHandlerDoesNotLogPromptOrStreamContentByDefault(t *testing.T) {
	t.Parallel()

	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{
		ReplaceAttr: dropRecordTime,
	}))

	bin := buildTestEcho(t)
	c, cleanup := a3.NewClient(
		a3.WithStateDir(t.TempDir()),
		a3.WithHandler(a3log.NewHandler(logger)),
	)
	defer cleanup()

	const secret = "classified-token"
	if _, err := c.Ask(context.Background(), a3.Request{
		Provider:    a3.ProviderTestEcho,
		CommandPath: bin,
		Prompt:      secret,
	}); err != nil {
		t.Fatal(err)
	}

	if strings.Contains(logs.String(), secret) {
		t.Fatalf("logs contain prompt or stream content: %s", logs.String())
	}
}

func TestHandlerLogsRunFinishedTiming(t *testing.T) {
	t.Parallel()

	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{
		ReplaceAttr: dropRecordTime,
	}))
	handler := a3log.NewHandler(logger)

	started := time.Date(2026, 2, 3, 4, 5, 6, 789123456, time.UTC)
	finished := started.Add(2*time.Second + 345*time.Millisecond)
	handler.Finished(context.Background(), a3.Result{
		ID:         "process_timing",
		Provider:   a3.ProviderClaude,
		ExitCode:   0,
		StartedAt:  started,
		FinishedAt: finished,
		Duration:   finished.Sub(started),
	})

	records := decodeRecords(t, logs.String())
	assertRecord(t, records, "a3 process finished", map[string]any{
		"id":          "process_timing",
		"provider":    string(a3.ProviderClaude),
		"started_at":  started.Format(time.RFC3339Nano),
		"finished_at": finished.Format(time.RFC3339Nano),
		"duration_ms": float64(2345),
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
