// Test overview:
//
// System under test: Pi provider command builder.
// These tests exercise RPC mode, session, extra args, and managed transport flag rejection.
// The suite protects a3's Pi RPC transport contract from provider flag regressions.

package pi

import (
	"reflect"
	"strings"
	"testing"

	"github.com/grafana/a3/internal/providers"
)

func TestBuildAddsRPCModeSessionAndExtraArgs(t *testing.T) {
	t.Parallel()

	req := providers.Request{
		CommandPath:  "pi",
		Prompt:       "hello",
		Continuation: "session-123",
		ExtraArgs:    []string{"--provider", "anthropic", "--model", "claude-sonnet-4-5"},
	}
	spec, err := Build(req)
	if err != nil {
		t.Fatal(err)
	}

	wantArgs := []string{"--mode", "rpc", "--session", "session-123", "--provider", "anthropic", "--model", "claude-sonnet-4-5"}
	if spec.Path != "pi" || !reflect.DeepEqual(spec.Args, wantArgs) {
		t.Fatalf("got %q %#v, want pi %#v", spec.Path, spec.Args, wantArgs)
	}
}

func TestParseOwnsPiStreamEvents(t *testing.T) {
	t.Parallel()

	event := Parse(`{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"hello"}}`)
	wantText := []providers.TextFragment{{ID: "agent", Delta: "hello"}}
	if !event.Recognized || !reflect.DeepEqual(event.Text, wantText) {
		t.Fatalf("event = %#v, want text %#v", event, wantText)
	}
	event = Parse(`{"type":"tool_execution_start","toolCallId":"tool-1","toolName":"bash","args":{"command":"go test ./..."}}`)
	wantActivity := []providers.Activity{{ID: "pi:tool-1", Kind: "command", Status: "running", Label: "go test ./...", Detail: `{"command":"go test ./..."}`}}
	if !reflect.DeepEqual(event.Activities, wantActivity) {
		t.Fatalf("activities = %#v, want %#v", event.Activities, wantActivity)
	}
}

func TestBuildRejectsTransportOverrides(t *testing.T) {
	t.Parallel()

	for _, args := range [][]string{{"--mode", "json"}, {"--mode=print"}, {"--print"}, {"-p"}} {
		_, err := Build(providers.Request{ExtraArgs: args})
		if err == nil || !strings.Contains(err.Error(), "pi transport flag") {
			t.Fatalf("args %q: err = %v, want pi transport flag error", args, err)
		}
	}
}
