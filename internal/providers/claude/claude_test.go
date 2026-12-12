// Test overview:
//
// System under test: Claude provider command builder.
// These tests exercise prompt, resume, extra args, environment, and workdir mapping.
// The suite protects provider-specific CLI arguments from regressions.

package claude

import (
	"reflect"
	"strings"
	"testing"

	"github.com/grafana/a3/internal/providers"
)

func TestBuildAddsPromptResumeAndExtraArgs(t *testing.T) {
	t.Parallel()

	req := providers.Request{
		CommandPath:  "claude",
		Prompt:       "hello",
		Continuation: "abc",
		ExtraArgs:    []string{"--model", "sonnet"},
		Env:          []string{"ANTHROPIC_API_KEY=test"},
		Workdir:      "/tmp/project",
	}
	spec, err := Build(req)
	if err != nil {
		t.Fatal(err)
	}

	wantArgs := []string{"--resume", "abc", "--print", "--output-format", "stream-json", "--verbose", "--include-partial-messages", "--input-format", "stream-json", "--permission-prompt-tool", "stdio", "--model", "sonnet"}
	if spec.Path != "claude" || !reflect.DeepEqual(spec.Args, wantArgs) {
		t.Fatalf("got %q %#v, want claude %#v", spec.Path, spec.Args, wantArgs)
	}
	if !reflect.DeepEqual(spec.Env, req.Env) {
		t.Fatalf("Env = %#v, want %#v", spec.Env, req.Env)
	}
	if spec.Workdir != "/tmp/project" {
		t.Fatalf("Workdir = %q, want /tmp/project", spec.Workdir)
	}
}

func TestBuildRejectsManagedPrintMode(t *testing.T) {
	t.Parallel()

	for _, arg := range []string{"--print", "-p", "--permission-prompt-tool"} {
		if _, err := Build(providers.Request{ExtraArgs: []string{arg}}); err == nil || !strings.Contains(err.Error(), "managed by a3") {
			t.Errorf("Build ExtraArgs %q error = %v, want managed argument error", arg, err)
		}
	}
}

func TestParseOwnsClaudeStreamEvents(t *testing.T) {
	t.Parallel()

	event := Parse(`{"type":"stream_event","session_id":"session-1","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"hello"}}}`)
	if !event.Recognized || event.Continuation != "session-1" {
		t.Fatalf("event = %#v, want recognized session", event)
	}
	wantText := []providers.TextFragment{{ID: "agent", Delta: "hello"}}
	if !reflect.DeepEqual(event.Text, wantText) {
		t.Fatalf("text = %#v, want %#v", event.Text, wantText)
	}

	event = Parse(`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"tool-1","name":"Bash","input":{"command":"go test ./..."}}]}}`)
	wantActivities := []providers.Activity{{
		ID: "claude:tool-1", Tool: "Bash", Kind: "command", Status: "running",
		Label: "go test ./...", Detail: `{"command":"go test ./..."}`,
	}}
	if !reflect.DeepEqual(event.Activities, wantActivities) {
		t.Fatalf("activities = %#v, want %#v", event.Activities, wantActivities)
	}

	event = Parse(`{"type":"result","subtype":"error_during_execution","is_error":true,"result":"authentication failed"}`)
	if event.Err == nil || !strings.Contains(event.Err.Error(), "authentication failed") {
		t.Fatalf("error = %v, want authentication failure", event.Err)
	}
}
