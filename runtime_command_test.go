// Test overview:
//
// System under test: construction of native structured-runtime commands for supported providers.
// These tests exercise provider flags, resume arguments, managed-option rejection, and exact command overrides.
// The suite protects production defaults while preserving StartCommand as an explicit escape hatch.

package a3

import (
	"reflect"
	"testing"
)

func TestBuildCommandSelectsNativeStructuredRuntime(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		provider Provider
		wantArgs []string
	}{
		{name: "claude", provider: Claude, wantArgs: []string{
			"--print", "--output-format", "stream-json", "--verbose", "--include-partial-messages",
			"--input-format", "stream-json", "--permission-mode", "dontAsk",
		}},
		{name: "codex", provider: Codex, wantArgs: []string{"app-server", "--stdio"}},
		{name: "gemini", provider: Gemini, wantArgs: []string{"--prompt", "hello", "--output-format", "stream-json"}},
		{name: "cursor", provider: Cursor, wantArgs: []string{"-p", "--force", "--output-format", "stream-json", "--stream-partial-output", "hello"}},
		{name: "qwen", provider: Qwen, wantArgs: []string{"--prompt", "hello", "--output-format", "stream-json", "--include-partial-messages"}},
		{name: "opencode", provider: Opencode, wantArgs: []string{"run", "--format", "json", "--", "hello"}},
		{name: "pi", provider: Pi, wantArgs: []string{"--mode", "rpc"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			spec, err := buildCommand(Request{Provider: tt.provider, Prompt: "hello", CommandPath: string(tt.provider), Workdir: "/workspace"})
			if err != nil {
				t.Fatal(err)
			}
			if spec.Path != string(tt.provider) || !reflect.DeepEqual(spec.Args, tt.wantArgs) {
				t.Fatalf("buildCommand = %q %#v, want %q %#v", spec.Path, spec.Args, tt.provider, tt.wantArgs)
			}
		})
	}
}

func TestCodexAppServerAllowsNativeArguments(t *testing.T) {
	t.Parallel()

	spec, err := buildCommand(Request{Provider: Codex, ExtraArgs: []string{"-c", `model="gpt-5"`, "--enable", "feature"}})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"app-server", "--stdio", "-c", `model="gpt-5"`, "--enable", "feature"}
	if !reflect.DeepEqual(spec.Args, want) {
		t.Fatalf("Args = %#v, want %#v", spec.Args, want)
	}
}
