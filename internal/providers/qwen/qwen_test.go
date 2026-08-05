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

func TestBuildAddsResumePromptAndExtraArgs(t *testing.T) {
	t.Parallel()

	req := providers.Request{
		CommandPath:  "qwen",
		Prompt:       "hello",
		Continuation: "jkl",
		ExtraArgs:    []string{"--model", "qwen3-coder-plus"},
	}
	spec, err := Build(req)
	if err != nil {
		t.Fatal(err)
	}

	wantArgs := []string{"--resume", "jkl", "--prompt", "hello", "--output-format", "stream-json", "--include-partial-messages", "--model", "qwen3-coder-plus"}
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
	wantActivity := []providers.Activity{{ID: "qwen:tool-1", Kind: "file-change", Status: "running", Label: "main.go", Detail: `{"file_path":"main.go"}`}}
	if !reflect.DeepEqual(event.Activities, wantActivity) {
		t.Fatalf("activities = %#v, want %#v", event.Activities, wantActivity)
	}
	event = Parse(`{"type":"result","is_error":true,"result":"model unavailable"}`)
	if event.Err == nil || !strings.Contains(event.Err.Error(), "model unavailable") {
		t.Fatalf("error = %v, want model unavailable", event.Err)
	}
}

func TestBuildRejectsPartialMessageOverride(t *testing.T) {
	t.Parallel()

	_, err := Build(providers.Request{ExtraArgs: []string{"--include-partial-messages=false"}})
	if err == nil || !strings.Contains(err.Error(), "managed by a3") {
		t.Fatalf("error = %v, want managed flag error", err)
	}
}
