// Tests for the Grafana-local stop_task patch. Not in upstream github.com/grafana/a3.
package claude

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/grafana/a3/internal/providers"
)

// lineWriter hands each line the runtime writes to the test.
type lineWriter struct{ lines chan string }

func (w lineWriter) Write(p []byte) (int, error) {
	for _, line := range strings.Split(strings.TrimSpace(string(p)), "\n") {
		w.lines <- line
	}
	return len(p), nil
}

func (lineWriter) Close() error { return nil }

func runningSubagent(t *testing.T) (*Runtime, lineWriter) {
	t.Helper()
	stdin := lineWriter{lines: make(chan string, 8)}
	runtime := NewRuntime(stdin, RuntimeConfig{}, RuntimeCallbacks{})
	runtime.HandleLine(`{"type":"system","subtype":"task_started","task_id":"a0b","tool_use_id":"toolu_agent","subagent_type":"general-purpose","task_type":"local_agent","session_id":"s1"}`)
	return runtime, stdin
}

func stopAndAnswer(t *testing.T, runtime *Runtime, stdin lineWriter, answer func(requestID string) string) error {
	t.Helper()
	result := make(chan error, 1)
	go func() { result <- runtime.StopThread(context.Background(), "toolu_agent") }()
	var request struct {
		Type      string `json:"type"`
		RequestID string `json:"request_id"`
		Request   struct {
			Subtype string `json:"subtype"`
			TaskID  string `json:"task_id"`
		} `json:"request"`
	}
	select {
	case line := <-stdin.lines:
		if err := json.Unmarshal([]byte(line), &request); err != nil {
			t.Fatalf("decode request: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("no stop_task request")
	}
	if request.Type != "control_request" || request.Request.Subtype != "stop_task" || request.Request.TaskID != "a0b" {
		t.Fatalf("request = %+v, want stop_task for task a0b", request)
	}
	runtime.HandleLine(answer(request.RequestID))
	select {
	case err := <-result:
		return err
	case <-time.After(time.Second):
		t.Fatal("StopThread did not return")
		return nil
	}
}

func TestStopThreadSendsStopTaskForTheSubagentsTask(t *testing.T) {
	runtime, stdin := runningSubagent(t)
	err := stopAndAnswer(t, runtime, stdin, func(id string) string {
		return `{"type":"control_response","response":{"subtype":"success","request_id":"` + id + `","response":{}}}`
	})
	if err != nil {
		t.Fatalf("StopThread() error = %v", err)
	}
}

func TestARefusedStopTaskReturnsTheReason(t *testing.T) {
	runtime, stdin := runningSubagent(t)
	var failures []error
	runtime.callbacks.Error = func(err error) { failures = append(failures, err) }
	err := stopAndAnswer(t, runtime, stdin, func(id string) string {
		return `{"type":"control_response","response":{"subtype":"error","request_id":"` + id + `","error":"No task found"}}`
	})
	if err == nil || !strings.Contains(err.Error(), "No task found") {
		t.Fatalf("StopThread() error = %v, want the refusal", err)
	}
	if len(failures) != 0 {
		t.Fatalf("a refused stop must not fail the run: %v", failures)
	}
}

func TestStopThreadRefusesAThreadThatIsNotRunning(t *testing.T) {
	runtime, _ := runningSubagent(t)
	if err := runtime.StopThread(context.Background(), "toolu_other"); !errors.Is(err, providers.ErrThreadNotRunning) {
		t.Fatalf("unknown thread: error = %v, want ErrThreadNotRunning", err)
	}
	runtime.HandleLine(`{"type":"system","subtype":"task_notification","task_id":"a0b","tool_use_id":"toolu_agent","status":"completed","session_id":"s1"}`)
	if err := runtime.StopThread(context.Background(), "toolu_agent"); !errors.Is(err, providers.ErrThreadNotRunning) {
		t.Fatalf("ended thread: error = %v, want ErrThreadNotRunning", err)
	}
	runtime.HandleLine(`{"type":"system","subtype":"task_started","task_id":"b1","tool_use_id":"toolu_bash","task_type":"local_bash","session_id":"s1"}`)
	if err := runtime.StopThread(context.Background(), "toolu_bash"); !errors.Is(err, providers.ErrThreadNotRunning) {
		t.Fatalf("background command: error = %v, want ErrThreadNotRunning", err)
	}
}

func TestASubagentsPermissionRequestNamesItsThread(t *testing.T) {
	var captured []Interaction
	runtime := NewRuntime(nopWriteCloser{&bytes.Buffer{}}, RuntimeConfig{}, RuntimeCallbacks{
		Interaction: func(interaction Interaction) { captured = append(captured, interaction) },
	})
	runtime.HandleLine(`{"type":"system","subtype":"task_started","task_id":"a0b","tool_use_id":"toolu_agent","subagent_type":"general-purpose","task_type":"local_agent","session_id":"s1"}`)
	runtime.HandleLine(`{"type":"control_request","request_id":"perm-1","request":{"subtype":"can_use_tool","tool_name":"Bash","input":{"command":"date"},"agent_id":"a0b"}}`)
	runtime.HandleLine(`{"type":"control_request","request_id":"perm-2","request":{"subtype":"can_use_tool","tool_name":"Bash","input":{"command":"date"}}}`)

	if len(captured) != 2 {
		t.Fatalf("got %d interactions, want 2", len(captured))
	}
	if captured[0].ThreadID != "toolu_agent" {
		t.Fatalf("subagent request thread = %q, want the Agent call toolu_agent", captured[0].ThreadID)
	}
	if captured[1].ThreadID != "" {
		t.Fatalf("main request thread = %q, want none", captured[1].ThreadID)
	}
}
