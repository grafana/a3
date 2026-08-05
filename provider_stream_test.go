// Test overview:
//
// System under test: normalization of native provider streams into ordered a3 events.
// These tests exercise text, tool activity, stable identifiers, conversation capture, terminal failures, and provider-specific event shapes.
// The suite protects equivalent public behavior across Claude, Gemini, Qwen, OpenCode, and Pi.

package a3

import (
	"context"
	"reflect"
	"strings"
	"testing"
)

func TestProviderStreamsNormalizeTextAndActivities(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		provider   Provider
		lines      []string
		wantText   string
		wantEvents []ActivityEvent
	}{
		{
			name: "claude", provider: Claude, wantText: "hello",
			lines: []string{
				`{"type":"stream_event","session_id":"claude-session","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"hello"}}}`,
				`{"type":"assistant","session_id":"claude-session","message":{"role":"assistant","content":[{"type":"tool_use","id":"tool-1","name":"Bash","input":{"command":"go test ./..."}}]}}`,
				`{"type":"user","session_id":"claude-session","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tool-1","is_error":false}]}}`,
			},
			wantEvents: []ActivityEvent{
				{ID: "claude:tool-1", Kind: ActivityKindCommand, Status: StatusRunning, Label: "go test ./...", Detail: `{"command":"go test ./..."}`, TextOffset: 5},
				{ID: "claude:tool-1", Kind: ActivityKindCommand, Status: StatusCompleted, Label: "go test ./...", Detail: `{"command":"go test ./..."}`, TextOffset: 5},
			},
		},
		{
			name: "gemini", provider: Gemini, wantText: "hello",
			lines: []string{
				`{"type":"init","session_id":"gemini-session"}`,
				`{"type":"message","role":"assistant","content":"hello","delta":true}`,
				`{"type":"tool_use","tool_id":"tool-1","tool_name":"run_shell_command","parameters":{"command":"go test ./..."}}`,
				`{"type":"tool_result","tool_id":"tool-1","status":"success"}`,
			},
			wantEvents: []ActivityEvent{
				{ID: "gemini:tool-1", Kind: ActivityKindCommand, Status: StatusRunning, Label: "go test ./...", Detail: `{"command":"go test ./..."}`, TextOffset: 5},
				{ID: "gemini:tool-1", Kind: ActivityKindCommand, Status: StatusCompleted, Label: "go test ./...", Detail: `{"command":"go test ./..."}`, TextOffset: 5},
			},
		},
		{
			name: "cursor", provider: Cursor, wantText: "hello world",
			lines: []string{
				`{"type":"system","subtype":"init","session_id":"cursor-session"}`,
				`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"hello "}]},"session_id":"cursor-session"}`,
				`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"world"}]},"session_id":"cursor-session"}`,
				`{"type":"tool_call","subtype":"started","call_id":"tool-1","tool_call":{"shellToolCall":{"args":{"command":"go test ./..."}}},"session_id":"cursor-session"}`,
				`{"type":"tool_call","subtype":"completed","call_id":"tool-1","tool_call":{"shellToolCall":{"args":{"command":"go test ./..."},"result":{"success":{"exitCode":0}}}},"session_id":"cursor-session"}`,
				`{"type":"result","subtype":"success","is_error":false,"result":"hello world","session_id":"cursor-session"}`,
			},
			wantEvents: []ActivityEvent{
				{ID: "cursor:tool-1", Kind: ActivityKindCommand, Status: StatusRunning, Label: "go test ./...", Detail: `{"command":"go test ./..."}`, TextOffset: 11},
				{ID: "cursor:tool-1", Kind: ActivityKindCommand, Status: StatusCompleted, Label: "go test ./...", Detail: `{"command":"go test ./..."}`, TextOffset: 11},
			},
		},
		{
			name: "qwen", provider: Qwen, wantText: "hello",
			lines: []string{
				`{"type":"stream_event","session_id":"qwen-session","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"hello"}}}`,
				`{"type":"stream_event","session_id":"qwen-session","event":{"type":"content_block_start","content_block":{"type":"tool_use","id":"tool-1","name":"write_file","input":{"file_path":"main.go"}}}}`,
				`{"type":"user","session_id":"qwen-session","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tool-1","is_error":false}]}}`,
			},
			wantEvents: []ActivityEvent{
				{ID: "qwen:tool-1", Kind: ActivityKindFileChange, Status: StatusRunning, Label: "main.go", Detail: `{"file_path":"main.go"}`, TextOffset: 5},
				{ID: "qwen:tool-1", Kind: ActivityKindFileChange, Status: StatusCompleted, Label: "main.go", Detail: `{"file_path":"main.go"}`, TextOffset: 5},
			},
		},
		{
			name: "opencode", provider: Opencode, wantText: "hello",
			lines: []string{
				`{"type":"text","sessionID":"opencode-session","part":{"text":"hello"}}`,
				`{"type":"tool_use","sessionID":"opencode-session","part":{"id":"part-1","type":"tool","tool":"bash","state":{"status":"completed","input":{"command":"go test ./..."}}}}`,
			},
			wantEvents: []ActivityEvent{
				{ID: "opencode:part-1", Kind: ActivityKindCommand, Status: StatusRunning, Label: "go test ./...", Detail: `{"command":"go test ./..."}`, TextOffset: 5},
				{ID: "opencode:part-1", Kind: ActivityKindCommand, Status: StatusCompleted, Label: "go test ./...", Detail: `{"command":"go test ./..."}`, TextOffset: 5},
			},
		},
		{
			name: "pi", provider: Pi, wantText: "hello",
			lines: []string{
				`{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"hello"}}`,
				`{"type":"tool_execution_start","toolCallId":"tool-1","toolName":"bash","args":{"command":"go test ./..."}}`,
				`{"type":"tool_execution_end","toolCallId":"tool-1","toolName":"bash","isError":false}`,
			},
			wantEvents: []ActivityEvent{
				{ID: "pi:tool-1", Kind: ActivityKindCommand, Status: StatusRunning, Label: "go test ./...", Detail: `{"command":"go test ./..."}`, TextOffset: 5},
				{ID: "pi:tool-1", Kind: ActivityKindCommand, Status: StatusCompleted, Label: "bash", Detail: `{"command":"go test ./..."}`, TextOffset: 5},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			process := newActivityTestProcess()
			process.req.Provider = tt.provider
			process.result.Provider = tt.provider
			for _, line := range tt.lines {
				process.appendStreamFromEvent(Event{Type: EventStdout, Data: line})
			}
			if got := process.streamMessage(); got != tt.wantText {
				t.Fatalf("text = %q, want %q", got, tt.wantText)
			}
			var activities []ActivityEvent
			for _, raw := range process.streamEvents {
				if event, ok := raw.(ActivityEvent); ok {
					event.Time = event.Time.Round(0)
					activities = append(activities, event)
				}
			}
			for i := range activities {
				activities[i].Time = tt.wantEvents[i].Time
			}
			if !reflect.DeepEqual(activities, tt.wantEvents) {
				t.Fatalf("activities = %#v, want %#v", activities, tt.wantEvents)
			}
			if tt.provider != Pi && process.result.Continuation == "" {
				t.Fatalf("continuation is empty, want %s native session", tt.provider)
			}
		})
	}
}

func TestClaudeNativeSkillToolNormalizesAsSkillActivity(t *testing.T) {
	t.Parallel()

	process := newActivityTestProcess()
	process.req.Provider = Claude
	for _, line := range []string{
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"skill-1","name":"Skill","input":{"skill":"documents"}}]}}`,
		`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"skill-1","is_error":false}]}}`,
	} {
		process.appendStreamFromEvent(Event{Type: EventStdout, Data: line})
	}

	want := []ActivityEvent{
		{ID: "claude:skill-1", Kind: ActivityKindSkill, Status: StatusRunning, Label: "documents", Detail: `{"skill":"documents"}`},
		{ID: "claude:skill-1", Kind: ActivityKindSkill, Status: StatusCompleted, Label: "documents", Detail: `{"skill":"documents"}`},
	}
	got := activityEventsWithoutTime(process.streamEvents)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("activities = %#v, want %#v", got, want)
	}
}

func TestGeminiNativeSkillToolNormalizesAsSkillActivity(t *testing.T) {
	t.Parallel()

	process := newActivityTestProcess()
	process.req.Provider = Gemini
	for _, line := range []string{
		`{"type":"tool_use","tool_id":"skill-1","tool_name":"activate_skill","parameters":{"skill_name":"documents"}}`,
		`{"type":"tool_result","tool_id":"skill-1","status":"success"}`,
	} {
		process.appendStreamFromEvent(Event{Type: EventStdout, Data: line})
	}

	want := []ActivityEvent{
		{ID: "gemini:skill-1", Kind: ActivityKindSkill, Status: StatusRunning, Label: "documents", Detail: `{"skill_name":"documents"}`},
		{ID: "gemini:skill-1", Kind: ActivityKindSkill, Status: StatusCompleted, Label: "documents", Detail: `{"skill_name":"documents"}`},
	}
	got := activityEventsWithoutTime(process.streamEvents)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("activities = %#v, want %#v", got, want)
	}
}

func TestQwenNativeSkillToolNormalizesAsSkillActivity(t *testing.T) {
	t.Parallel()

	process := newActivityTestProcess()
	process.req.Provider = Qwen
	for _, line := range []string{
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"skill-1","name":"skill","input":{"name":"documents"}}]}}`,
		`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"skill-1","is_error":false}]}}`,
	} {
		process.appendStreamFromEvent(Event{Type: EventStdout, Data: line})
	}

	want := []ActivityEvent{
		{ID: "qwen:skill-1", Kind: ActivityKindSkill, Status: StatusRunning, Label: "documents", Detail: `{"name":"documents"}`},
		{ID: "qwen:skill-1", Kind: ActivityKindSkill, Status: StatusCompleted, Label: "documents", Detail: `{"name":"documents"}`},
	}
	got := activityEventsWithoutTime(process.streamEvents)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("activities = %#v, want %#v", got, want)
	}
}

func TestOpenCodeNativeSkillToolNormalizesAsSkillActivity(t *testing.T) {
	t.Parallel()

	process := newActivityTestProcess()
	process.req.Provider = Opencode
	process.appendStreamFromEvent(Event{
		Type: EventStdout,
		Data: `{"type":"tool_use","part":{"id":"skill-1","type":"tool","tool":"skill","state":{"status":"completed","input":{"name":"documents"}}}}`,
	})

	want := []ActivityEvent{
		{ID: "opencode:skill-1", Kind: ActivityKindSkill, Status: StatusRunning, Label: "documents", Detail: `{"name":"documents"}`},
		{ID: "opencode:skill-1", Kind: ActivityKindSkill, Status: StatusCompleted, Label: "documents", Detail: `{"name":"documents"}`},
	}
	got := activityEventsWithoutTime(process.streamEvents)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("activities = %#v, want %#v", got, want)
	}
}

func TestPiSkillFileReadRemainsOrdinaryToolActivity(t *testing.T) {
	t.Parallel()

	process := newActivityTestProcess()
	process.req.Provider = Pi
	for _, line := range []string{
		`{"type":"tool_execution_start","toolCallId":"read-1","toolName":"read","args":{"path":"/skills/documents/SKILL.md"}}`,
		`{"type":"tool_execution_end","toolCallId":"read-1","toolName":"read","isError":false}`,
	} {
		process.appendStreamFromEvent(Event{Type: EventStdout, Data: line})
	}

	got := activityEventsWithoutTime(process.streamEvents)
	if len(got) != 2 {
		t.Fatalf("activities = %#v, want two lifecycle updates", got)
	}
	for _, event := range got {
		if event.Kind != ActivityKindTool {
			t.Fatalf("activity kind = %q, want ordinary tool", event.Kind)
		}
	}
}

func activityEventsWithoutTime(events []StreamEvent) []ActivityEvent {
	activities := []ActivityEvent{}
	for _, raw := range events {
		if event, ok := raw.(ActivityEvent); ok {
			event.Time = event.Time.Round(0)
			activities = append(activities, event)
		}
	}
	return activities
}

func TestOpenCodeTextPartsPreserveMessageBoundaries(t *testing.T) {
	t.Parallel()

	process := newActivityTestProcess()
	process.req.Provider = Opencode
	for _, line := range []string{
		`{"type":"text","sessionID":"opencode-session","part":{"id":"text-1","text":"hello"}}`,
		`{"type":"text","sessionID":"opencode-session","part":{"id":"text-2","text":"world"}}`,
	} {
		process.appendStreamFromEvent(Event{Type: EventStdout, Data: line})
	}

	if got := process.streamMessage(); got != "hello\nworld" {
		t.Fatalf("text = %q, want message boundary", got)
	}
}

func TestProviderStreamsSurfaceTerminalFailures(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		provider Provider
		line     string
		want     string
	}{
		{
			name:     "claude result",
			provider: Claude,
			line:     `{"type":"result","subtype":"error_during_execution","is_error":true,"result":"authentication failed"}`,
			want:     "authentication failed",
		},
		{
			name:     "qwen result",
			provider: Qwen,
			line:     `{"type":"result","subtype":"error_during_execution","is_error":true,"result":"model unavailable"}`,
			want:     "model unavailable",
		},
		{
			name:     "gemini result",
			provider: Gemini,
			line:     `{"type":"result","status":"error","error":{"message":"quota exhausted"}}`,
			want:     "quota exhausted",
		},
		{
			name:     "cursor result",
			provider: Cursor,
			line:     `{"type":"result","subtype":"error_during_execution","is_error":true,"result":"authentication failed"}`,
			want:     "authentication failed",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			process := newActivityTestProcess()
			process.req.Provider = tt.provider
			process.appendStreamFromEvent(Event{Type: EventStdout, Data: tt.line})
			process.mu.Lock()
			got := process.protocolErr
			process.mu.Unlock()
			if got == nil || !strings.Contains(got.Error(), tt.want) {
				t.Fatalf("protocol error = %v, want %q", got, tt.want)
			}
		})
	}
}

func TestProviderStreamsKeepToolFailuresScopedToActivities(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		provider Provider
		line     string
	}{
		{
			name:     "claude",
			provider: Claude,
			line:     `{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tool-1","is_error":true,"content":"command failed"}]}}`,
		},
		{
			name:     "qwen",
			provider: Qwen,
			line:     `{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tool-1","is_error":true,"content":"command failed"}]}}`,
		},
		{
			name:     "gemini",
			provider: Gemini,
			line:     `{"type":"tool_result","tool_id":"tool-1","status":"error","error":{"message":"command failed"}}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			process := newActivityTestProcess()
			process.req.Provider = tt.provider
			process.appendStreamFromEvent(Event{Type: EventStdout, Data: tt.line})
			process.mu.Lock()
			got := process.protocolErr
			process.mu.Unlock()
			if got != nil {
				t.Fatalf("protocol error = %v, want nil", got)
			}
		})
	}
}

func TestClientAskFailsOnStructuredProviderErrorWithSuccessfulExit(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()
	go func() {
		process := fake.waitForProcess(t)
		process.stdout.WriteString(`{"type":"result","status":"error","error":{"message":"quota exhausted"}}` + "\n")
		process.finish(nil)
	}()

	result, err := client.Ask(context.Background(), Request{Provider: Gemini, Prompt: "run the CI task"})
	if err == nil || !strings.Contains(err.Error(), "quota exhausted") {
		t.Fatalf("error = %v, want quota exhausted", err)
	}
	if result.ExitCode != 0 {
		t.Fatalf("exit code = %d, want provider's successful process exit", result.ExitCode)
	}
}
