// Test overview:
//
// System under test: the Claude stream-json line parser that classifies provider stdout
// into renderable assistant blocks, stable result metadata, ignored Claude metadata,
// or plain-text passthrough.
// These tests protect the current CLI renderer behavior while making the parsed shape
// reusable by later stream enrichment work.

package a3claude

import (
	"reflect"
	"testing"
)

func TestParseLineAssistantBlocks(t *testing.T) {
	t.Parallel()

	got := ParseLine(`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"hello from Claude"},{"type":"thinking","thinking":"hidden chain"},{"type":"tool_use","id":"tool_1","name":"Bash","input":{"command":"ls -la","limit":2,"paths":[".","pkg"]}}]}}`)

	if got.Action != Assistant {
		t.Fatalf("Action = %v, want %v", got.Action, Assistant)
	}

	want := []Block{
		{Type: TextBlock, Text: "hello from Claude"},
		{Type: ThinkingBlock, Thinking: "hidden chain"},
		{Type: ToolUseBlock, ID: "tool_1", Name: "Bash", Input: `{"command":"ls -la","limit":2,"paths":[".","pkg"]}`},
	}
	if !reflect.DeepEqual(got.Blocks, want) {
		t.Fatalf("Blocks = %#v, want %#v", got.Blocks, want)
	}
}

func TestParseLineIgnoresClaudeMetadata(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		line string
	}{
		{name: "system init", line: `{"type":"system","subtype":"init","session_id":"abc","tools":["Bash","Read"]}`},
		{name: "stream event", line: `{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"par"}}}`},
		{name: "empty line", line: "   \t "},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := ParseLine(tt.line)
			if got.Action != Ignore {
				t.Fatalf("Action = %v, want %v", got.Action, Ignore)
			}
			if len(got.Blocks) != 0 {
				t.Fatalf("Blocks = %#v, want none", got.Blocks)
			}
		})
	}
}

func TestParseLineUserToolResults(t *testing.T) {
	t.Parallel()

	t.Run("string content", func(t *testing.T) {
		t.Parallel()

		got := ParseLine(`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tool_1","content":"file1.txt\nfile2.txt","is_error":false}]}}`)
		if got.Action != User {
			t.Fatalf("Action = %v, want %v", got.Action, User)
		}
		want := []Block{{Type: ToolResultBlock, ToolUseID: "tool_1", Text: "file1.txt\nfile2.txt"}}
		if !reflect.DeepEqual(got.Blocks, want) {
			t.Fatalf("Blocks = %#v, want %#v", got.Blocks, want)
		}
	})

	t.Run("text-array content with error", func(t *testing.T) {
		t.Parallel()

		got := ParseLine(`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tool_2","content":[{"type":"text","text":"boom"}],"is_error":true}]}}`)
		if got.Action != User {
			t.Fatalf("Action = %v, want %v", got.Action, User)
		}
		want := []Block{{Type: ToolResultBlock, ToolUseID: "tool_2", Text: "boom", IsError: true}}
		if !reflect.DeepEqual(got.Blocks, want) {
			t.Fatalf("Blocks = %#v, want %#v", got.Blocks, want)
		}
	})
}

func TestParseLineResultMetadata(t *testing.T) {
	t.Parallel()

	got := ParseLine(`{"type":"result","subtype":"success","session_id":"session_123","result":"final Claude answer","is_error":false,"duration_ms":1234,"duration_api_ms":567,"num_turns":3,"total_cost_usd":0.0123,"model":"claude-sonnet-4-20250514","usage":{"input_tokens":10,"output_tokens":20}}`)

	if got.Action != Result {
		t.Fatalf("Action = %v, want %v", got.Action, Result)
	}
	if len(got.Blocks) != 0 {
		t.Fatalf("Blocks = %#v, want none", got.Blocks)
	}

	want := ResultMetadata{
		Subtype:       "success",
		SessionID:     "session_123",
		Result:        "final Claude answer",
		IsError:       boolPtr(false),
		DurationMS:    int64Ptr(1234),
		DurationAPIMS: int64Ptr(567),
		NumTurns:      int64Ptr(3),
		TotalCostUSD:  float64Ptr(0.0123),
		Model:         "claude-sonnet-4-20250514",
		Usage: map[string]int64{
			"input_tokens":  10,
			"output_tokens": 20,
		},
	}
	if !reflect.DeepEqual(got.Result, want) {
		t.Fatalf("Result = %#v, want %#v", got.Result, want)
	}
}

func TestParseLinePassthrough(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		line string
	}{
		{name: "plain text", line: "hello from a plain provider"},
		{name: "malformed JSON", line: "{not valid json"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := ParseLine(tt.line)
			if got.Action != Passthrough {
				t.Fatalf("Action = %v, want %v", got.Action, Passthrough)
			}
			if len(got.Blocks) != 0 {
				t.Fatalf("Blocks = %#v, want none", got.Blocks)
			}
		})
	}
}

func boolPtr(v bool) *bool {
	return &v
}

func int64Ptr(v int64) *int64 {
	return &v
}

func float64Ptr(v float64) *float64 {
	return &v
}
