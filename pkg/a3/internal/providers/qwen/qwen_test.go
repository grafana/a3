// Test overview:
//
// System under test: Qwen provider command builder.
// These tests exercise resume, prompt, and extra argument mapping.
// The suite protects provider-specific CLI arguments from regressions.

package qwen

import (
	"reflect"
	"testing"

	"github.com/grafana/a3/pkg/a3/internal/providers"
)

func TestBuildAddsResumePromptAndExtraArgs(t *testing.T) {
	t.Parallel()

	req := providers.Request{
		CommandPath:  "qwen",
		Prompt:       "hello",
		Conversation: conversation("qwen", "jkl"),
		ExtraArgs:    []string{"--model", "qwen3-coder-plus"},
	}
	spec, err := Build(req)
	if err != nil {
		t.Fatal(err)
	}

	wantArgs := []string{"--resume", "jkl", "--prompt", "hello", "--output-format", "stream-json", "--include-partial-messages", "--model", "qwen3-coder-plus"}
	if spec.Path != "qwen" || !reflect.DeepEqual(spec.Args, wantArgs) {
		t.Fatalf("got %q %#v, want qwen %#v", spec.Path, spec.Args, wantArgs)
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
