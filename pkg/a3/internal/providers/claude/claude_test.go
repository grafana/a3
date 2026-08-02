// Test overview:
//
// System under test: Claude provider command builder.
// These tests exercise prompt, resume, extra args, environment, and workdir mapping.
// The suite protects provider-specific CLI arguments from regressions.

package claude

import (
	"reflect"
	"testing"

	"github.com/grafana/a3/pkg/a3/internal/providers"
)

func TestBuildAddsPromptResumeAndExtraArgs(t *testing.T) {
	t.Parallel()

	req := providers.Request{
		CommandPath:  "claude",
		Prompt:       "hello",
		Conversation: conversation("claude", "abc"),
		ExtraArgs:    []string{"--model", "sonnet", "--json"},
		Env:          []string{"ANTHROPIC_API_KEY=test"},
		Workdir:      "/tmp/project",
	}
	spec, err := Build(req)
	if err != nil {
		t.Fatal(err)
	}

	wantArgs := []string{"-p", "hello", "--resume", "abc", "--output-format", "stream-json", "--verbose", "--include-partial-messages", "--model", "sonnet", "--json"}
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

func conversation(provider, value string) providers.ConversationLookup {
	return func(got string) (string, error) {
		if got == provider {
			return value, nil
		}
		return "", nil
	}
}
