// Test overview:
//
// System under test: Gemini provider command builder.
// These tests exercise prompt and extra argument mapping.
// The suite protects provider-specific CLI arguments from regressions.

package gemini

import (
	"reflect"
	"strings"
	"testing"

	"github.com/grafana/a3/internal/providers"
)

func TestBuildAddsPromptAndExtraArgs(t *testing.T) {
	t.Parallel()

	spec, err := Build(providers.Request{
		CommandPath:  "gemini",
		Prompt:       "hello",
		Continuation: "session-1",
		ExtraArgs:    []string{"--model", "gemini-2.5-pro", "--yolo"},
	})
	if err != nil {
		t.Fatal(err)
	}

	wantArgs := []string{"--prompt", "hello", "--resume", "session-1", "--output-format", "stream-json", "--model", "gemini-2.5-pro", "--yolo"}
	if spec.Path != "gemini" || !reflect.DeepEqual(spec.Args, wantArgs) {
		t.Fatalf("got %q %#v, want gemini %#v", spec.Path, spec.Args, wantArgs)
	}
}

func TestParseOwnsGeminiStreamEvents(t *testing.T) {
	t.Parallel()

	event := Parse(`{"type":"init","session_id":"session-1"}`)
	if !event.Recognized || event.Continuation != "session-1" {
		t.Fatalf("init event = %#v", event)
	}
	event = Parse(`{"type":"message","role":"assistant","content":"hello","delta":true}`)
	wantText := []providers.TextFragment{{ID: "agent", Delta: "hello"}}
	if !reflect.DeepEqual(event.Text, wantText) {
		t.Fatalf("text = %#v, want %#v", event.Text, wantText)
	}
	event = Parse(`{"type":"tool_use","tool_id":"tool-1","tool_name":"run_shell_command","parameters":{"command":"go test ./..."}}`)
	wantActivity := []providers.Activity{{ID: "gemini:tool-1", Kind: "command", Status: "running", Label: "go test ./...", Detail: `{"command":"go test ./..."}`}}
	if !reflect.DeepEqual(event.Activities, wantActivity) {
		t.Fatalf("activities = %#v, want %#v", event.Activities, wantActivity)
	}
	event = Parse(`{"type":"result","status":"error","error":{"message":"quota exhausted"}}`)
	if event.Err == nil || !strings.Contains(event.Err.Error(), "quota exhausted") {
		t.Fatalf("error = %v, want quota exhausted", event.Err)
	}
}
