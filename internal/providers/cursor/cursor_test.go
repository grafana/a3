// Test overview:
//
// System under test: Cursor Agent CLI command construction.
// These tests protect a3-managed headless transport flags from provider-native overrides.

package cursor

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/grafana/a3/internal/providers"
)

func TestBuildRejectsManagedTransportArgs(t *testing.T) {
	t.Parallel()
	for _, arg := range []string{"-p", "--print", "-f", "--force", "--yolo", "--output-format=json", "--stream-partial-output", "--resume", "--continue"} {
		_, err := Build(providers.Request{ExtraArgs: []string{arg}})
		if err == nil || !strings.Contains(err.Error(), "managed by a3") {
			t.Fatalf("arg %q: error = %v, want managed argument error", arg, err)
		}
	}
}

func TestBuildStartsTheACPAgentAndKeepsExtraArgs(t *testing.T) {
	t.Parallel()

	spec, err := Build(providers.Request{
		CommandPath:  "cursor-agent",
		Prompt:       "hello",
		Continuation: "session-1",
		ExtraArgs:    []string{"--trust"},
	})
	if err != nil {
		t.Fatal(err)
	}
	// The prompt and resumed session belong to the protocol, not to argv.
	want := []string{"--trust", "acp"}
	if !reflect.DeepEqual(spec.Args, want) {
		t.Fatalf("Args = %#v, want %#v", spec.Args, want)
	}
}

func TestParseOwnsCursorStreamEvents(t *testing.T) {
	t.Parallel()

	event := Parse(`{"type":"system","subtype":"init","session_id":"cursor-session"}`)
	if !event.Recognized || event.Continuation != "cursor-session" {
		t.Fatalf("init event = %#v", event)
	}
	event = Parse(`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"hello"}]}}`)
	wantText := []providers.TextFragment{{ID: "agent", Delta: "hello"}}
	if !reflect.DeepEqual(event.Text, wantText) {
		t.Fatalf("text = %#v, want %#v", event.Text, wantText)
	}
	event = Parse(`{"type":"tool_call","subtype":"started","call_id":"tool-1","tool_call":{"shellToolCall":{"args":{"command":"go test ./..."}}}}`)
	wantActivity := []providers.Activity{{ID: "cursor:tool-1", Tool: "shellToolCall", Kind: "command", Status: "running", Label: "go test ./...", Detail: `{"command":"go test ./..."}`}}
	if !reflect.DeepEqual(event.Activities, wantActivity) {
		t.Fatalf("activities = %#v, want %#v", event.Activities, wantActivity)
	}
	event = Parse(`{"type":"result","subtype":"error_during_execution","is_error":true,"result":"authentication failed"}`)
	if event.Err == nil || !strings.Contains(event.Err.Error(), "authentication failed") {
		t.Fatalf("error = %v, want authentication failure", event.Err)
	}
}

func TestBuildPutsCallerOptionsBeforeTheACPCommand(t *testing.T) {
	spec, err := Build(providers.Request{CommandPath: "/opt/cursor-agent", ExtraArgs: []string{"--sandbox", "enabled"}})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"--sandbox", "enabled", "acp"}; !slices.Equal(spec.Args, want) {
		t.Fatalf("args = %q, want %q", spec.Args, want)
	}
	if _, err := Build(providers.Request{ExtraArgs: []string{"--force"}}); err == nil {
		t.Fatal("a managed flag was accepted")
	}
}
