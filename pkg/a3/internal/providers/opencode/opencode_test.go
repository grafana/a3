// Test overview:
//
// System under test: opencode provider command builder.
// These tests exercise run, session, extra args, and prompt ordering.
// The suite protects provider-specific CLI arguments from regressions.

package opencode

import (
	"reflect"
	"testing"

	"github.com/grafana/a3/pkg/a3/internal/providers"
)

func TestBuildAddsRunSessionExtraArgsAndPrompt(t *testing.T) {
	t.Parallel()

	req := providers.Request{
		CommandPath:  "opencode",
		Prompt:       "--help",
		Conversation: conversation("opencode", "ghi"),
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

func conversation(provider, value string) providers.ConversationLookup {
	return func(got string) (string, error) {
		if got == provider {
			return value, nil
		}
		return "", nil
	}
}
