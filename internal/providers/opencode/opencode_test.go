// Test overview:
//
// System under test: opencode provider command builder.
// These tests exercise run, session, extra args, and prompt ordering.
// The suite protects provider-specific CLI arguments from regressions.

package opencode

import (
	"reflect"
	"testing"

	"github.com/grafana/a3/internal/providers"
)

func TestBuildAddsRunSessionExtraArgsAndPrompt(t *testing.T) {
	t.Parallel()

	req := providers.Request{
		CommandPath:  "opencode",
		Prompt:       "--help",
		Continuation: "ghi",
		ExtraArgs:    []string{"--model", "glm-4.5"},
	}
	spec, err := Build(req)
	if err != nil {
		t.Fatal(err)
	}

	wantArgs := []string{"run", "--session", "ghi", "--format", "json", "--model", "glm-4.5", "--", "--help"}
	if spec.Path != "opencode" || !reflect.DeepEqual(spec.Args, wantArgs) {
		t.Fatalf("got %q %#v, want opencode %#v", spec.Path, spec.Args, wantArgs)
	}
}

func TestParseOwnsOpenCodeStreamEvents(t *testing.T) {
	t.Parallel()

	event := Parse(`{"type":"text","sessionID":"session-1","part":{"id":"text-1","text":"hello"}}`)
	if !event.Recognized || event.Continuation != "session-1" {
		t.Fatalf("event = %#v, want recognized session", event)
	}
	wantText := []providers.TextFragment{{ID: "text-1", Text: "hello", Complete: true}}
	if !reflect.DeepEqual(event.Text, wantText) {
		t.Fatalf("text = %#v, want %#v", event.Text, wantText)
	}
	event = Parse(`{"type":"text","text":"top-level text"}`)
	wantText = []providers.TextFragment{{Text: "top-level text", Complete: true}}
	if !reflect.DeepEqual(event.Text, wantText) {
		t.Fatalf("top-level text = %#v, want %#v", event.Text, wantText)
	}
	event = Parse(`{"type":"tool_use","part":{"id":"part-1","type":"tool","tool":"bash","state":{"status":"completed","input":{"command":"go test ./..."}}}}`)
	wantActivities := []providers.Activity{
		{ID: "opencode:part-1", Kind: "command", Status: "running", Label: "go test ./...", Detail: `{"command":"go test ./..."}`},
		{ID: "opencode:part-1", Kind: "command", Status: "completed", Label: "go test ./..."},
	}
	if !reflect.DeepEqual(event.Activities, wantActivities) {
		t.Fatalf("activities = %#v, want %#v", event.Activities, wantActivities)
	}
}
