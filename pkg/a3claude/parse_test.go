// Test overview:
//
// System under test: the Claude stream-json line parser that classifies provider stdout
// into renderable assistant blocks, ignored Claude metadata, or plain-text passthrough.
// These tests protect the current CLI renderer behavior while making the parsed shape
// reusable by later Sigil enrichment work.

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
		{name: "result", line: `{"type":"result","subtype":"success","result":"done","session_id":"abc"}`},
		{name: "stream event", line: `{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"par"}}}`},
		{name: "tool result", line: `{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tool_1","content":"done"}]}}`},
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
