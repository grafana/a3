// Test overview:
//
// System under test: Gemini provider command builder.
// These tests exercise ACP transport selection and extra argument mapping.
// The suite protects provider-specific CLI arguments from regressions.

package gemini

import (
	"reflect"
	"strings"
	"testing"

	"github.com/grafana/a3/internal/providers"
)

func TestBuildStartsTheACPAgentAndKeepsExtraArgs(t *testing.T) {
	t.Parallel()

	spec, err := Build(providers.Request{
		CommandPath:  "gemini",
		Prompt:       "hello",
		Continuation: "session-1",
		ExtraArgs:    []string{"--yolo"},
	})
	if err != nil {
		t.Fatal(err)
	}

	// The prompt and resumed session belong to the protocol, not to argv.
	wantArgs := []string{"--acp", "--yolo"}
	if spec.Path != "gemini" || !reflect.DeepEqual(spec.Args, wantArgs) {
		t.Fatalf("got %q %#v, want gemini %#v", spec.Path, spec.Args, wantArgs)
	}
}

func TestBuildRejectsManagedTransportArgs(t *testing.T) {
	t.Parallel()

	for _, arg := range []string{"--acp", "--experimental-acp", "--output-format=json", "-o", "--prompt", "-p", "--resume", "-r"} {
		if _, err := Build(providers.Request{ExtraArgs: []string{arg}}); err == nil || !strings.Contains(err.Error(), "managed by a3") {
			t.Fatalf("arg %q: error = %v, want managed argument error", arg, err)
		}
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
	wantActivity := []providers.Activity{{ID: "gemini:tool-1", Tool: "run_shell_command", Kind: "command", Status: "running", Label: "go test ./...", Detail: `{"command":"go test ./..."}`}}
	if !reflect.DeepEqual(event.Activities, wantActivity) {
		t.Fatalf("activities = %#v, want %#v", event.Activities, wantActivity)
	}
	event = Parse(`{"type":"result","status":"error","error":{"message":"quota exhausted"}}`)
	if event.Err == nil || !strings.Contains(event.Err.Error(), "quota exhausted") {
		t.Fatalf("error = %v, want quota exhausted", event.Err)
	}
}
