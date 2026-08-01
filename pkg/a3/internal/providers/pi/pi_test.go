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

	"github.com/grafana/a3/pkg/a3/internal/providers"
)

func TestBuildAddsRPCModeSessionAndExtraArgs(t *testing.T) {
	t.Parallel()

	req := providers.Request{
		CommandPath:  "pi",
		Prompt:       "hello",
		Conversation: conversation("pi", "session-123"),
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

func TestBuildRejectsTransportOverrides(t *testing.T) {
	t.Parallel()

	for _, args := range [][]string{{"--mode", "json"}, {"--mode=print"}, {"--print"}, {"-p"}} {
		_, err := Build(providers.Request{ExtraArgs: args})
		if err == nil || !strings.Contains(err.Error(), "pi transport flag") {
			t.Fatalf("args %q: err = %v, want pi transport flag error", args, err)
		}
	}
}

func conversation(provider, value string) providers.ConversationLookup {
	return func(got string) (string, error) {
		if got == provider {
			return value, nil
		}
		return "", nil
	}
}
