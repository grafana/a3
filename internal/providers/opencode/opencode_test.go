// Test overview:
//
// System under test: opencode provider command builder.
// These tests exercise ACP transport selection, managed flags, and extra args.
// The suite protects provider-specific CLI arguments from regressions.

package opencode

import (
	"reflect"
	"strings"
	"testing"

	"github.com/grafana/a3/internal/providers"
)

func TestBuildStartsTheACPAgentAndKeepsExtraArgs(t *testing.T) {
	t.Parallel()

	req := providers.Request{
		CommandPath:  "opencode",
		Prompt:       "--help",
		Continuation: "ghi",
		ExtraArgs:    []string{"--print-logs"},
	}
	spec, err := Build(req)
	if err != nil {
		t.Fatal(err)
	}

	// The prompt, resumed session, and model belong to the protocol; OpenCode's
	// acp subcommand accepts no model flag at all.
	wantArgs := []string{"acp", "--print-logs"}
	if spec.Path != "opencode" || !reflect.DeepEqual(spec.Args, wantArgs) {
		t.Fatalf("got %q %#v, want opencode %#v", spec.Path, spec.Args, wantArgs)
	}
}

func TestBuildRejectsManagedTransportArgs(t *testing.T) {
	t.Parallel()

	for _, arg := range []string{"--format", "--session", "-s", "--continue", "-c", "--model", "-m", "--auto", "--prompt"} {
		if _, err := Build(providers.Request{ExtraArgs: []string{arg}}); err == nil || !strings.Contains(err.Error(), "managed by a3") {
			t.Fatalf("arg %q: error = %v, want managed argument error", arg, err)
		}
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
		{ID: "opencode:part-1", Tool: "bash", Kind: "command", Status: "running", Label: "go test ./...", Detail: `{"command":"go test ./..."}`},
		{ID: "opencode:part-1", Tool: "bash", Kind: "command", Status: "completed", Label: "go test ./..."},
	}
	if !reflect.DeepEqual(event.Activities, wantActivities) {
		t.Fatalf("activities = %#v, want %#v", event.Activities, wantActivities)
	}
}
