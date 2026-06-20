// Test overview:
//
// System under test: optional Sigil RunHandler adapter for a3 run lifecycles.
// These tests protect conservative generation mapping, explicit prompt capture policy,
// run metadata, nonzero exit error recording, nil best-effort behavior, and the rule
// that raw stdout/stderr events are not captured.

//go:build a3sigil

package a3sigil

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/grafana/a3/pkg/a3"
	"github.com/grafana/sigil/sdks/go/sigil"
)

type testContextKey struct{}

func TestHandlerMapsSuccessfulRunGeneration(t *testing.T) {
	t.Parallel()

	startSeedAt := time.Date(2026, 6, 20, 15, 59, 59, 0, time.UTC)
	startedAt := time.Date(2026, 6, 20, 16, 0, 0, 0, time.UTC)
	finishedAt := time.Date(2026, 6, 20, 16, 2, 3, 0, time.UTC)
	callCtx := context.WithValue(context.Background(), testContextKey{}, "sigil-call")
	recorder := &fakeGenerationRecorder{}
	client := &fakeGenerationClient{
		ctx:      callCtx,
		recorder: recorder,
	}
	handler := newHandler(client, Options{
		AgentName:    "a3",
		AgentVersion: "test-version",
	})

	info := a3.RunInfo{
		ID:              "run_123",
		Name:            "write release notes",
		Provider:        a3.ProviderClaude,
		Prompt:          "confidential prompt text",
		Workdir:         "/workspace/a3",
		OutputLogDir:    "/tmp/a3-logs",
		StartedAt:       startSeedAt,
		PID:             1234,
		PGID:            1235,
		CommandPath:     "/opt/a3/bin/claude",
		CommandArgCount: 6,
		Conversation:    a3.ConversationID("conversation_123"),
	}
	runCtx := handler.RunStarted(context.Background(), info)
	if got := runCtx.Value(testContextKey{}); got != "sigil-call" {
		t.Fatalf("returned context value = %v, want sigil call context", got)
	}

	starts := client.startsSnapshot()
	if len(starts) != 1 {
		t.Fatalf("starts = %d, want 1", len(starts))
	}
	start := starts[0]
	if start.ID != info.ID {
		t.Fatalf("start ID = %q, want %q", start.ID, info.ID)
	}
	if start.ConversationID != string(info.Conversation) {
		t.Fatalf("start ConversationID = %q, want %q", start.ConversationID, info.Conversation)
	}
	if start.AgentName != "a3" || start.AgentVersion != "test-version" {
		t.Fatalf("start agent = %q/%q, want a3/test-version", start.AgentName, start.AgentVersion)
	}
	if start.Mode != sigil.GenerationModeSync {
		t.Fatalf("start Mode = %q, want %q", start.Mode, sigil.GenerationModeSync)
	}
	if start.StartedAt != startSeedAt {
		t.Fatalf("start StartedAt = %v, want %v", start.StartedAt, startSeedAt)
	}
	if start.Model.Provider != string(info.Provider) {
		t.Fatalf("start Model.Provider = %q, want %q", start.Model.Provider, info.Provider)
	}
	if start.Model.Name != "" {
		t.Fatalf("start Model.Name = %q, want empty until a stable model name exists", start.Model.Name)
	}
	assertMetadataString(t, start.Metadata, "run_id", "run_123")
	assertMetadataString(t, start.Metadata, "task_name", "write release notes")
	assertMetadataString(t, start.Metadata, "workdir", "/workspace/a3")
	assertMetadataString(t, start.Metadata, "output_log_dir", "/tmp/a3-logs")
	assertMetadataInt(t, start.Metadata, "pid", 1234)
	assertMetadataInt(t, start.Metadata, "pgid", 1235)
	assertMetadataString(t, start.Metadata, "command_path", "/opt/a3/bin/claude")
	assertMetadataInt(t, start.Metadata, "command_arg_count", 6)

	result := a3.RunResult{
		RunID:        "run_123",
		Provider:     a3.ProviderClaude,
		Conversation: a3.ConversationID("conversation_123"),
		Output:       "final answer\n",
		ExitCode:     0,
		StartedAt:    startedAt,
		FinishedAt:   finishedAt,
		Duration:     finishedAt.Sub(startedAt),
		OutputLogPaths: map[string]string{
			"stdout": "/tmp/a3-logs/stdout.log",
			"stderr": "/tmp/a3-logs/stderr.log",
		},
	}
	handler.RunFinished(runCtx, result)

	if got := recorder.callErrorsSnapshot(); len(got) != 0 {
		t.Fatalf("call errors = %v, want none", got)
	}
	if !recorder.ended() {
		t.Fatal("recorder was not ended")
	}
	results := recorder.resultsSnapshot()
	if len(results) != 1 {
		t.Fatalf("results = %d, want 1", len(results))
	}
	got := results[0].generation
	if got.ID != "run_123" {
		t.Fatalf("generation ID = %q, want run_123", got.ID)
	}
	if got.ConversationID != "conversation_123" {
		t.Fatalf("generation ConversationID = %q, want conversation_123", got.ConversationID)
	}
	if got.AgentName != "a3" || got.AgentVersion != "test-version" {
		t.Fatalf("generation agent = %q/%q, want a3/test-version", got.AgentName, got.AgentVersion)
	}
	if got.Mode != sigil.GenerationModeSync {
		t.Fatalf("generation Mode = %q, want %q", got.Mode, sigil.GenerationModeSync)
	}
	if got.Model.Provider != string(a3.ProviderClaude) {
		t.Fatalf("generation Model.Provider = %q, want %q", got.Model.Provider, a3.ProviderClaude)
	}
	if got.Model.Name != "" {
		t.Fatalf("generation Model.Name = %q, want empty until a stable model name exists", got.Model.Name)
	}
	if got.StartedAt != startedAt {
		t.Fatalf("generation StartedAt = %v, want %v", got.StartedAt, startedAt)
	}
	if got.CompletedAt != finishedAt {
		t.Fatalf("generation CompletedAt = %v, want %v", got.CompletedAt, finishedAt)
	}
	if len(got.Input) != 0 {
		t.Fatalf("generation Input = %#v, want none because RunInfo has no prompt", got.Input)
	}
	if text := onlyMessageText(t, got.Output); text != "final answer\n" {
		t.Fatalf("generation Output text = %q, want final answer", text)
	}
	assertMetadataString(t, got.Metadata, "run_id", "run_123")
	assertMetadataInt(t, got.Metadata, "exit_code", 0)
	assertMetadataInt(t, got.Metadata, "pid", 1234)
	assertMetadataInt(t, got.Metadata, "pgid", 1235)
	assertMetadataString(t, got.Metadata, "command_path", "/opt/a3/bin/claude")
	assertMetadataInt(t, got.Metadata, "command_arg_count", 6)
	assertMetadataInt64(t, got.Metadata, "duration_ms", 123000)
	if paths, ok := got.Metadata["output_log_paths"].(map[string]string); !ok || !reflect.DeepEqual(paths, result.OutputLogPaths) {
		t.Fatalf("output_log_paths metadata = %#v, want %#v", got.Metadata["output_log_paths"], result.OutputLogPaths)
	}
	if results[0].err != nil {
		t.Fatalf("result mapping error = %v, want nil", results[0].err)
	}
	if got := recorder.operationsSnapshot(); !reflect.DeepEqual(got, []string{"SetResult", "End"}) {
		t.Fatalf("recorder operations = %v, want SetResult then End", got)
	}
}

func TestHandlerPromptInputCaptureRequiresExplicitOption(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		opts      Options
		wantInput bool
	}{
		{
			name: "default skips prompt input",
			opts: Options{AgentName: "a3"},
		},
		{
			name:      "explicit option captures prompt input",
			opts:      Options{AgentName: "a3", CapturePromptInput: true},
			wantInput: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			recorder := &fakeGenerationRecorder{}
			handler := newHandler(&fakeGenerationClient{recorder: recorder}, tt.opts)
			runCtx := handler.RunStarted(context.Background(), a3.RunInfo{
				ID:       "run_prompt_capture",
				Provider: a3.ProviderCodex,
				Prompt:   "write a confidential plan",
			})
			handler.RunFinished(runCtx, a3.RunResult{
				RunID:    "run_prompt_capture",
				Provider: a3.ProviderCodex,
				Output:   "done\n",
				ExitCode: 0,
			})

			results := recorder.resultsSnapshot()
			if len(results) != 1 {
				t.Fatalf("results = %d, want 1", len(results))
			}
			got := results[0].generation.Input
			if !tt.wantInput {
				if len(got) != 0 {
					t.Fatalf("generation Input = %#v, want none by default", got)
				}
				return
			}
			if text := onlyUserMessageText(t, got); text != "write a confidential plan" {
				t.Fatalf("generation Input text = %q, want prompt", text)
			}
		})
	}
}

func TestHandlerMapsExplicitRunModelName(t *testing.T) {
	t.Parallel()

	recorder := &fakeGenerationRecorder{}
	client := &fakeGenerationClient{recorder: recorder}
	handler := newHandler(client, Options{AgentName: "a3"})
	runCtx := handler.RunStarted(context.Background(), a3.RunInfo{
		ID:        "run_explicit_model",
		Provider:  a3.ProviderCodex,
		ModelName: "gpt-5.5",
	})

	starts := client.startsSnapshot()
	if len(starts) != 1 {
		t.Fatalf("starts = %d, want 1", len(starts))
	}
	start := starts[0]
	if start.Model.Provider != string(a3.ProviderCodex) {
		t.Fatalf("start Model.Provider = %q, want %q", start.Model.Provider, a3.ProviderCodex)
	}
	if start.Model.Name != "gpt-5.5" {
		t.Fatalf("start Model.Name = %q, want explicit model name", start.Model.Name)
	}

	handler.RunFinished(runCtx, a3.RunResult{
		RunID:    "run_explicit_model",
		Provider: a3.ProviderCodex,
		Output:   "done\n",
		ExitCode: 0,
	})

	results := recorder.resultsSnapshot()
	if len(results) != 1 {
		t.Fatalf("results = %d, want 1", len(results))
	}
	got := results[0].generation.Model
	if got.Provider != string(a3.ProviderCodex) {
		t.Fatalf("generation Model.Provider = %q, want %q", got.Provider, a3.ProviderCodex)
	}
	if got.Name != "gpt-5.5" {
		t.Fatalf("generation Model.Name = %q, want explicit model name", got.Name)
	}
}

func TestHandlerMapsBoundedStderrSummaryMetadata(t *testing.T) {
	t.Parallel()

	recorder := &fakeGenerationRecorder{}
	handler := newHandler(&fakeGenerationClient{recorder: recorder}, Options{AgentName: "a3"})
	runCtx := handler.RunStarted(context.Background(), a3.RunInfo{
		ID:       "run_stderr_summary",
		Provider: a3.ProviderClaude,
	})

	stderr := "provider failed: invalid request\n" + strings.Repeat("detail line\n", 80) + "tail-secret-token"
	handler.RunFinished(runCtx, a3.RunResult{
		RunID:    "run_stderr_summary",
		Provider: a3.ProviderClaude,
		Output:   "partial output\n",
		Stderr:   stderr,
		ExitCode: 1,
	})

	results := recorder.resultsSnapshot()
	if len(results) != 1 {
		t.Fatalf("results = %d, want 1", len(results))
	}
	metadata := results[0].generation.Metadata
	summary := metadataString(metadata, "stderr_summary")
	if summary == "" {
		t.Fatal("stderr_summary metadata is empty")
	}
	if len(summary) > 512 {
		t.Fatalf("stderr_summary length = %d, want <= 512", len(summary))
	}
	if strings.Contains(summary, "tail-secret-token") {
		t.Fatalf("stderr_summary leaked tail content: %q", summary)
	}
	assertMetadataBool(t, metadata, "stderr_truncated", true)
}

func TestHandlerMarksNonzeroExitAsCallError(t *testing.T) {
	t.Parallel()

	recorder := &fakeGenerationRecorder{}
	handler := newHandler(&fakeGenerationClient{recorder: recorder}, Options{AgentName: "a3"})
	runCtx := handler.RunStarted(context.Background(), a3.RunInfo{
		ID:           "run_456",
		Provider:     a3.ProviderCodex,
		Conversation: a3.ConversationID("conversation_456"),
		StartedAt:    time.Date(2026, 6, 20, 17, 0, 0, 0, time.UTC),
	})

	handler.RunFinished(runCtx, a3.RunResult{
		RunID:        "run_456",
		Provider:     a3.ProviderCodex,
		Conversation: a3.ConversationID("conversation_456"),
		Output:       "partial output\n",
		Stderr:       "provider secret should not be copied into call error",
		ExitCode:     7,
	})

	errs := recorder.callErrorsSnapshot()
	if len(errs) != 1 {
		t.Fatalf("call errors = %d, want 1", len(errs))
	}
	errText := errs[0].Error()
	if !strings.Contains(errText, "run_456") || !strings.Contains(errText, "exit code 7") {
		t.Fatalf("call error = %q, want run ID and exit code", errText)
	}
	if strings.Contains(errText, "provider secret") {
		t.Fatalf("call error leaked stderr content: %q", errText)
	}
	if got := recorder.operationsSnapshot(); !reflect.DeepEqual(got, []string{"SetCallError", "SetResult", "End"}) {
		t.Fatalf("recorder operations = %v, want SetCallError then SetResult then End", got)
	}
	results := recorder.resultsSnapshot()
	if len(results) != 1 {
		t.Fatalf("results = %d, want 1", len(results))
	}
	assertMetadataInt(t, results[0].generation.Metadata, "exit_code", 7)
	if text := onlyMessageText(t, results[0].generation.Output); text != "partial output\n" {
		t.Fatalf("generation Output text = %q, want partial output", text)
	}
}

func TestHandlerNilClientAndRecorderAreNonFatal(t *testing.T) {
	t.Parallel()

	handler := New(nil, Options{AgentName: "a3"})
	runCtx := handler.RunStarted(context.Background(), a3.RunInfo{ID: "run_nil", Provider: a3.ProviderClaude})
	handler.RunEvent(runCtx, a3.RunEvent{Type: a3.EventStdout, Data: "ignored"})
	handler.RunFinished(runCtx, a3.RunResult{RunID: "run_nil", Provider: a3.ProviderClaude})

	nilRecorderHandler := newHandler(&fakeGenerationClient{}, Options{AgentName: "a3"})
	runCtx = nilRecorderHandler.RunStarted(context.Background(), a3.RunInfo{ID: "run_no_recorder", Provider: a3.ProviderClaude})
	nilRecorderHandler.RunEvent(runCtx, a3.RunEvent{Type: a3.EventStderr, Data: "ignored"})
	nilRecorderHandler.RunFinished(runCtx, a3.RunResult{RunID: "run_no_recorder", Provider: a3.ProviderClaude, ExitCode: 1})
}

func TestHandlerShutdownClient(t *testing.T) {
	t.Parallel()

	client := &fakeGenerationClient{}
	handler := newHandler(client, Options{AgentName: "a3"})
	ctx := context.WithValue(context.Background(), testContextKey{}, "shutdown")

	if err := handler.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown returned error: %v", err)
	}

	contexts := client.shutdownContextsSnapshot()
	if len(contexts) != 1 {
		t.Fatalf("shutdown calls = %d, want 1", len(contexts))
	}
	if got := contexts[0].Value(testContextKey{}); got != "shutdown" {
		t.Fatalf("shutdown context value = %v, want shutdown", got)
	}
}

func TestHandlerShutdownNilAndUnsupportedClientsAreNonFatal(t *testing.T) {
	t.Parallel()

	var nilHandler *Handler
	if err := nilHandler.Shutdown(context.Background()); err != nil {
		t.Fatalf("nil handler Shutdown returned error: %v", err)
	}

	nilClientHandler := newHandler(nil, Options{AgentName: "a3"})
	if err := nilClientHandler.Shutdown(context.Background()); err != nil {
		t.Fatalf("nil client Shutdown returned error: %v", err)
	}

	unsupportedClientHandler := newHandler(noShutdownGenerationClient{}, Options{AgentName: "a3"})
	if err := unsupportedClientHandler.Shutdown(context.Background()); err != nil {
		t.Fatalf("unsupported client Shutdown returned error: %v", err)
	}
}

func TestHandlerShutdownErrorPropagates(t *testing.T) {
	t.Parallel()

	shutdownErr := errors.New("sigil shutdown failed")
	handler := newHandler(&fakeGenerationClient{shutdownErr: shutdownErr}, Options{AgentName: "a3"})

	if err := handler.Shutdown(context.Background()); !errors.Is(err, shutdownErr) {
		t.Fatalf("Shutdown error = %v, want %v", err, shutdownErr)
	}
}

func TestHandlerRunFinishedDoesNotShutdownClient(t *testing.T) {
	t.Parallel()

	recorder := &fakeGenerationRecorder{}
	client := &fakeGenerationClient{recorder: recorder}
	handler := newHandler(client, Options{AgentName: "a3"})
	runCtx := handler.RunStarted(context.Background(), a3.RunInfo{
		ID:       "run_explicit_shutdown",
		Provider: a3.ProviderClaude,
	})

	handler.RunFinished(runCtx, a3.RunResult{
		RunID:    "run_explicit_shutdown",
		Provider: a3.ProviderClaude,
		ExitCode: 0,
	})

	if got := client.shutdownContextsSnapshot(); len(got) != 0 {
		t.Fatalf("shutdown calls = %d, want none until Shutdown is called explicitly", len(got))
	}
}

func TestHandlerDoesNotCaptureRawRunEventContent(t *testing.T) {
	t.Parallel()

	recorder := &fakeGenerationRecorder{}
	client := &fakeGenerationClient{recorder: recorder}
	handler := newHandler(client, Options{AgentName: "a3"})
	runCtx := handler.RunStarted(context.Background(), a3.RunInfo{
		ID:        "run_events",
		Provider:  a3.ProviderGemini,
		StartedAt: time.Date(2026, 6, 20, 18, 0, 0, 0, time.UTC),
	})

	handler.RunEvent(runCtx, a3.RunEvent{Type: a3.EventStdout, Data: "raw stdout secret"})
	handler.RunEvent(runCtx, a3.RunEvent{Type: a3.EventStderr, Data: "raw stderr secret"})
	handler.RunFinished(runCtx, a3.RunResult{
		RunID:    "run_events",
		Provider: a3.ProviderGemini,
		Output:   "final output only\n",
		ExitCode: 0,
	})

	results := recorder.resultsSnapshot()
	if len(results) != 1 {
		t.Fatalf("results = %d, want 1", len(results))
	}
	got := results[0].generation
	rendered := strings.Join([]string{
		onlyMessageText(t, got.Output),
		metadataString(got.Metadata, "run_id"),
		metadataString(got.Metadata, "task_name"),
		metadataString(got.Metadata, "workdir"),
		metadataString(got.Metadata, "output_log_dir"),
	}, "\n")
	if strings.Contains(rendered, "raw stdout secret") || strings.Contains(rendered, "raw stderr secret") {
		t.Fatalf("generation captured raw event content: %#v", got)
	}
	if text := onlyMessageText(t, got.Output); text != "final output only\n" {
		t.Fatalf("generation Output text = %q, want final output only", text)
	}
}

func TestHandlerMapsClaudeStreamAssistantBlocksToSigilOutput(t *testing.T) {
	t.Parallel()

	recorder := &fakeGenerationRecorder{}
	handler := newHandler(&fakeGenerationClient{recorder: recorder}, Options{AgentName: "a3"})
	runCtx := handler.RunStarted(context.Background(), a3.RunInfo{
		ID:       "run_claude_stream",
		Provider: a3.ProviderClaude,
	})

	handler.RunEvent(runCtx, a3.RunEvent{
		Type: a3.EventStdout,
		Data: `{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"hello from Claude"},{"type":"thinking","thinking":"hidden chain"},{"type":"tool_use","id":"tool_1","name":"Bash","input":{"command":"ls -la","limit":2}}]}}`,
	})
	handler.RunFinished(runCtx, a3.RunResult{
		RunID:    "run_claude_stream",
		Provider: a3.ProviderClaude,
		Output:   "final plain output should not win\n",
		ExitCode: 0,
	})

	results := recorder.resultsSnapshot()
	if len(results) != 1 {
		t.Fatalf("results = %d, want 1", len(results))
	}
	output := results[0].generation.Output
	if len(output) != 1 {
		t.Fatalf("generation Output = %#v, want one assistant message", output)
	}
	message := output[0]
	if message.Role != sigil.RoleAssistant {
		t.Fatalf("message role = %q, want %q", message.Role, sigil.RoleAssistant)
	}

	wantParts := []sigil.Part{
		sigil.TextPart("hello from Claude"),
		sigil.ThinkingPart("hidden chain"),
		sigil.ToolCallPart(sigil.ToolCall{
			ID:        "tool_1",
			Name:      "Bash",
			InputJSON: json.RawMessage(`{"command":"ls -la","limit":2}`),
		}),
	}
	if !reflect.DeepEqual(message.Parts, wantParts) {
		t.Fatalf("message parts = %#v, want %#v", message.Parts, wantParts)
	}
}

func TestHandlerMapsClaudeResultMetadataToSigilGeneration(t *testing.T) {
	t.Parallel()

	recorder := &fakeGenerationRecorder{}
	handler := newHandler(&fakeGenerationClient{recorder: recorder}, Options{AgentName: "a3"})
	runCtx := handler.RunStarted(context.Background(), a3.RunInfo{
		ID:        "run_claude_result_metadata",
		Provider:  a3.ProviderClaude,
		ModelName: "claude-start-model",
	})

	handler.RunEvent(runCtx, a3.RunEvent{
		Type: a3.EventStdout,
		Data: `{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"structured assistant output\n"}]}}`,
	})
	handler.RunEvent(runCtx, a3.RunEvent{
		Type: a3.EventStdout,
		Data: `{"type":"result","subtype":"success","session_id":"session_123","result":"metadata result must not replace output","is_error":false,"duration_ms":1234,"duration_api_ms":567,"num_turns":3,"total_cost_usd":0.0123,"model":"claude-sonnet-4-20250514","usage":{"input_tokens":10,"output_tokens":20}}`,
	})
	handler.RunFinished(runCtx, a3.RunResult{
		RunID:    "run_claude_result_metadata",
		Provider: a3.ProviderClaude,
		Output:   "plain final output must not win\n",
		ExitCode: 0,
	})

	results := recorder.resultsSnapshot()
	if len(results) != 1 {
		t.Fatalf("results = %d, want 1", len(results))
	}
	got := results[0].generation
	if got.Model.Name != "claude-sonnet-4-20250514" {
		t.Fatalf("generation Model.Name = %q, want Claude result model", got.Model.Name)
	}
	if text := onlyMessageText(t, got.Output); text != "structured assistant output\n" {
		t.Fatalf("generation Output text = %q, want structured assistant output", text)
	}
	if _, ok := got.Metadata["claude_result"]; ok {
		t.Fatalf("claude_result metadata = %#v, want full result text omitted", got.Metadata["claude_result"])
	}

	assertMetadataString(t, got.Metadata, "claude_session_id", "session_123")
	assertMetadataString(t, got.Metadata, "claude_result_subtype", "success")
	assertMetadataBool(t, got.Metadata, "claude_is_error", false)
	assertMetadataInt64(t, got.Metadata, "claude_duration_ms", 1234)
	assertMetadataInt64(t, got.Metadata, "claude_duration_api_ms", 567)
	assertMetadataInt64(t, got.Metadata, "claude_num_turns", 3)
	assertMetadataFloat64(t, got.Metadata, "claude_total_cost_usd", 0.0123)
	if usage, ok := got.Metadata["claude_usage"].(map[string]int64); !ok || !reflect.DeepEqual(usage, map[string]int64{
		"input_tokens":  10,
		"output_tokens": 20,
	}) {
		t.Fatalf("claude_usage metadata = %#v, want token usage", got.Metadata["claude_usage"])
	}
}

func TestHandlerKeepsFinalOutputForNonClaudeOrMalformedStreamEvents(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		provider a3.Provider
		event    a3.RunEvent
	}{
		{
			name:     "non-Claude stdout",
			provider: a3.ProviderGemini,
			event: a3.RunEvent{
				Type: a3.EventStdout,
				Data: `{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"structured event should not win"}]}}`,
			},
		},
		{
			name:     "malformed Claude stdout",
			provider: a3.ProviderClaude,
			event: a3.RunEvent{
				Type: a3.EventStdout,
				Data: `{not valid json`,
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			recorder := &fakeGenerationRecorder{}
			handler := newHandler(&fakeGenerationClient{recorder: recorder}, Options{AgentName: "a3"})
			runCtx := handler.RunStarted(context.Background(), a3.RunInfo{
				ID:       "run_final_output",
				Provider: tt.provider,
			})

			handler.RunEvent(runCtx, tt.event)
			handler.RunFinished(runCtx, a3.RunResult{
				RunID:    "run_final_output",
				Provider: tt.provider,
				Output:   "final output only\n",
				ExitCode: 0,
			})

			results := recorder.resultsSnapshot()
			if len(results) != 1 {
				t.Fatalf("results = %d, want 1", len(results))
			}
			if text := onlyMessageText(t, results[0].generation.Output); text != "final output only\n" {
				t.Fatalf("generation Output text = %q, want final output only", text)
			}
		})
	}
}

func assertMetadataString(t *testing.T, metadata map[string]any, key, want string) {
	t.Helper()

	if got := metadataString(metadata, key); got != want {
		t.Fatalf("metadata[%q] = %q, want %q", key, got, want)
	}
}

func assertMetadataInt(t *testing.T, metadata map[string]any, key string, want int) {
	t.Helper()

	got, ok := metadata[key].(int)
	if !ok {
		t.Fatalf("metadata[%q] = %#v, want int", key, metadata[key])
	}
	if got != want {
		t.Fatalf("metadata[%q] = %d, want %d", key, got, want)
	}
}

func assertMetadataInt64(t *testing.T, metadata map[string]any, key string, want int64) {
	t.Helper()

	got, ok := metadata[key].(int64)
	if !ok {
		t.Fatalf("metadata[%q] = %#v, want int64", key, metadata[key])
	}
	if got != want {
		t.Fatalf("metadata[%q] = %d, want %d", key, got, want)
	}
}

func assertMetadataBool(t *testing.T, metadata map[string]any, key string, want bool) {
	t.Helper()

	got, ok := metadata[key].(bool)
	if !ok {
		t.Fatalf("metadata[%q] = %#v, want bool", key, metadata[key])
	}
	if got != want {
		t.Fatalf("metadata[%q] = %v, want %v", key, got, want)
	}
}

func assertMetadataFloat64(t *testing.T, metadata map[string]any, key string, want float64) {
	t.Helper()

	got, ok := metadata[key].(float64)
	if !ok {
		t.Fatalf("metadata[%q] = %#v, want float64", key, metadata[key])
	}
	if got != want {
		t.Fatalf("metadata[%q] = %v, want %v", key, got, want)
	}
}

func metadataString(metadata map[string]any, key string) string {
	value, _ := metadata[key].(string)
	return value
}

func onlyMessageText(t *testing.T, messages []sigil.Message) string {
	t.Helper()

	if len(messages) != 1 {
		t.Fatalf("messages = %#v, want exactly one message", messages)
	}
	message := messages[0]
	if message.Role != sigil.RoleAssistant {
		t.Fatalf("message role = %q, want %q", message.Role, sigil.RoleAssistant)
	}
	if len(message.Parts) != 1 {
		t.Fatalf("message parts = %#v, want exactly one part", message.Parts)
	}
	part := message.Parts[0]
	if part.Kind != sigil.PartKindText {
		t.Fatalf("message part kind = %q, want %q", part.Kind, sigil.PartKindText)
	}
	return part.Text
}

func onlyUserMessageText(t *testing.T, messages []sigil.Message) string {
	t.Helper()

	if len(messages) != 1 {
		t.Fatalf("messages = %#v, want exactly one message", messages)
	}
	message := messages[0]
	if message.Role != sigil.RoleUser {
		t.Fatalf("message role = %q, want %q", message.Role, sigil.RoleUser)
	}
	if len(message.Parts) != 1 {
		t.Fatalf("message parts = %#v, want exactly one part", message.Parts)
	}
	part := message.Parts[0]
	if part.Kind != sigil.PartKindText {
		t.Fatalf("message part kind = %q, want %q", part.Kind, sigil.PartKindText)
	}
	return part.Text
}

type fakeGenerationClient struct {
	mu               sync.Mutex
	ctx              context.Context
	recorder         generationRecorder
	starts           []sigil.GenerationStart
	shutdownContexts []context.Context
	shutdownErr      error
}

func (c *fakeGenerationClient) StartGeneration(ctx context.Context, start sigil.GenerationStart) (context.Context, generationRecorder) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.starts = append(c.starts, start)
	if c.ctx != nil {
		ctx = c.ctx
	}
	return ctx, c.recorder
}

func (c *fakeGenerationClient) startsSnapshot() []sigil.GenerationStart {
	c.mu.Lock()
	defer c.mu.Unlock()

	return append([]sigil.GenerationStart(nil), c.starts...)
}

func (c *fakeGenerationClient) Shutdown(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.shutdownContexts = append(c.shutdownContexts, ctx)
	return c.shutdownErr
}

func (c *fakeGenerationClient) shutdownContextsSnapshot() []context.Context {
	c.mu.Lock()
	defer c.mu.Unlock()

	return append([]context.Context(nil), c.shutdownContexts...)
}

type noShutdownGenerationClient struct{}

func (noShutdownGenerationClient) StartGeneration(ctx context.Context, _ sigil.GenerationStart) (context.Context, generationRecorder) {
	return ctx, nil
}

type generationResult struct {
	generation sigil.Generation
	err        error
}

type fakeGenerationRecorder struct {
	mu         sync.Mutex
	callErrs   []error
	results    []generationResult
	endCalled  bool
	operations []string
}

func (r *fakeGenerationRecorder) SetCallError(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.callErrs = append(r.callErrs, err)
	r.operations = append(r.operations, "SetCallError")
}

func (r *fakeGenerationRecorder) SetResult(generation sigil.Generation, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.results = append(r.results, generationResult{generation: generation, err: err})
	r.operations = append(r.operations, "SetResult")
}

func (r *fakeGenerationRecorder) End() {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.endCalled = true
	r.operations = append(r.operations, "End")
}

func (r *fakeGenerationRecorder) callErrorsSnapshot() []error {
	r.mu.Lock()
	defer r.mu.Unlock()

	return append([]error(nil), r.callErrs...)
}

func (r *fakeGenerationRecorder) resultsSnapshot() []generationResult {
	r.mu.Lock()
	defer r.mu.Unlock()

	return append([]generationResult(nil), r.results...)
}

func (r *fakeGenerationRecorder) operationsSnapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()

	return append([]string(nil), r.operations...)
}

func (r *fakeGenerationRecorder) ended() bool {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.endCalled
}
