// Test overview:
//
// System under test: Codex provider command builder.
// These tests exercise app-server transport selection and native extra arguments.
// The suite protects provider-specific CLI arguments from regressions.

package codex

import (
	"reflect"
	"testing"

	"github.com/grafana/a3/pkg/a3/internal/providers"
)

func TestBuildAddsAppServerAndNativeArgs(t *testing.T) {
	t.Parallel()

	req := providers.Request{
		CommandPath:  "codex",
		Prompt:       "hello",
		Conversation: conversation("codex", "def"),
		ExtraArgs:    []string{"-c", `model="gpt-5.5"`, "--enable", "feature"},
	}
	spec, err := Build(req)
	if err != nil {
		t.Fatal(err)
	}

	wantArgs := []string{"app-server", "--stdio", "-c", `model="gpt-5.5"`, "--enable", "feature"}
	if spec.Path != "codex" || !reflect.DeepEqual(spec.Args, wantArgs) {
		t.Fatalf("got %q %#v, want codex %#v", spec.Path, spec.Args, wantArgs)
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
