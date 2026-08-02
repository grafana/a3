// Test overview:
//
// System under test: Qwen provider command builder.
// These tests exercise resume, prompt, live structured output, managed flags, and extra argument mapping.
// The suite protects provider-specific CLI arguments from regressions.

package qwen

import (
	"reflect"
	"strings"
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

func TestBuildRejectsPartialMessageOverride(t *testing.T) {
	t.Parallel()

	_, err := Build(providers.Request{ExtraArgs: []string{"--include-partial-messages=false"}})
	if err == nil || !strings.Contains(err.Error(), "managed by a3") {
		t.Fatalf("error = %v, want managed flag error", err)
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
