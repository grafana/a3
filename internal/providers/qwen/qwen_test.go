// Test overview:
//
// System under test: Qwen provider command builder.
// These tests exercise resume, prompt, live structured output, managed flags, and extra argument mapping.
// The suite protects provider-specific CLI arguments from regressions.

package qwen

import (
	"reflect"
	"strings"
	"testing"

	"github.com/grafana/a3/internal/providers"
)

func TestBuildStartsTheACPAgentAndKeepsExtraArgs(t *testing.T) {
	t.Parallel()

	req := providers.Request{
		CommandPath:  "qwen",
		Prompt:       "hello",
		Continuation: "jkl",
		ExtraArgs:    []string{"--safe-mode"},
	}
	spec, err := Build(req)
	if err != nil {
		t.Fatal(err)
	}

	// The prompt and resumed session belong to the protocol, not to argv.
	wantArgs := []string{"--acp", "--safe-mode"}
	if spec.Path != "qwen" || !reflect.DeepEqual(spec.Args, wantArgs) {
		t.Fatalf("got %q %#v, want qwen %#v", spec.Path, spec.Args, wantArgs)
	}
}

func TestParseOwnsQwenStreamEvents(t *testing.T) {
	t.Parallel()

	event := Parse(`{"type":"stream_event","session_id":"session-1","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"hello"}}}`)
	if !event.Recognized || event.Continuation != "session-1" {
		t.Fatalf("event = %#v, want recognized session", event)
	}
	wantText := []providers.TextFragment{{ID: "agent", Delta: "hello"}}
	if !reflect.DeepEqual(event.Text, wantText) {
		t.Fatalf("text = %#v, want %#v", event.Text, wantText)
	}
	event = Parse(`{"type":"stream_event","event":{"type":"content_block_start","content_block":{"type":"tool_use","id":"tool-1","name":"write_file","input":{"file_path":"main.go"}}}}`)
	wantActivity := []providers.Activity{{ID: "qwen:tool-1", Tool: "write_file", Kind: "file-change", Status: "running", Label: "main.go", Detail: `{"file_path":"main.go"}`}}
	if !reflect.DeepEqual(event.Activities, wantActivity) {
		t.Fatalf("activities = %#v, want %#v", event.Activities, wantActivity)
	}
	event = Parse(`{"type":"result","is_error":true,"result":"model unavailable"}`)
	if event.Err == nil || !strings.Contains(event.Err.Error(), "model unavailable") {
		t.Fatalf("error = %v, want model unavailable", event.Err)
	}
}

func TestBuildRejectsManagedTransportArgs(t *testing.T) {
	t.Parallel()

	for _, arg := range []string{"--acp", "--experimental-acp", "--include-partial-messages=false", "--output-format=json", "-o", "--prompt", "-p", "--resume", "-r", "--continue", "-c"} {
		if _, err := Build(providers.Request{ExtraArgs: []string{arg}}); err == nil || !strings.Contains(err.Error(), "managed by a3") {
			t.Fatalf("arg %q: error = %v, want managed argument error", arg, err)
		}
	}
}

func TestParseReadsThinkingDeltas(t *testing.T) {
	event := Parse(`{"type":"stream_event","session_id":"s","event":{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"Plan"}}}`)
	if len(event.Reasoning) != 1 || event.Reasoning[0].ID != "thinking-0" || event.Reasoning[0].Delta != "Plan" {
		t.Fatalf("reasoning = %+v, want one thinking-0 fragment", event.Reasoning)
	}
}
