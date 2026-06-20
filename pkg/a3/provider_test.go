// Test overview:
//
// System under test: provider command construction for supported a3 provider integrations.
// These tests exercise Claude, Codex, opencode, Gemini, Qwen, testecho, environment overrides, and explicit command paths.
// The suite protects provider CLI invocation contracts and native flag routing.

package a3

import (
	"reflect"
	"testing"
)

func TestBuildClaudeCommand(t *testing.T) {
	t.Parallel()
	conv := EncodeConversation(map[string]string{"claude": "abc", "codex": "keep"})
	spec, err := BuildCommand(Request{Provider: ProviderClaude, CommandPath: "claude", Prompt: "hello", Conversation: conv, ExtraArgs: []string{"--model", "sonnet", "--json"}})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"-p", "hello", "--resume", "abc", "--model", "sonnet", "--json"}
	if spec.Path != "claude" || !reflect.DeepEqual(spec.Args, want) {
		t.Fatalf("got %q %#v, want claude %#v", spec.Path, spec.Args, want)
	}
}

func TestBuildCodexCommand(t *testing.T) {
	t.Parallel()
	conv := EncodeConversation(map[string]string{"codex": "def"})
	spec, err := BuildCommand(Request{Provider: ProviderCodex, CommandPath: "codex", Prompt: "hello", Conversation: conv, ExtraArgs: []string{"--model", "gpt-5.5", "--json"}})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"exec", "--resume", "def", "--model", "gpt-5.5", "--json", "hello"}
	if spec.Path != "codex" || !reflect.DeepEqual(spec.Args, want) {
		t.Fatalf("got %q %#v, want codex %#v", spec.Path, spec.Args, want)
	}
}

func TestBuildOpencodeCommand(t *testing.T) {
	t.Parallel()
	conv := EncodeConversation(map[string]string{"opencode": "ghi"})
	spec, err := BuildCommand(Request{Provider: ProviderOpencode, CommandPath: "opencode", Prompt: "hello", Conversation: conv})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"run", "--session", "ghi", "hello"}
	if spec.Path != "opencode" || !reflect.DeepEqual(spec.Args, want) {
		t.Fatalf("got %q %#v, want opencode %#v", spec.Path, spec.Args, want)
	}
}

func TestBuildGeminiCommand(t *testing.T) {
	t.Parallel()
	spec, err := BuildCommand(Request{Provider: ProviderGemini, CommandPath: "gemini", Prompt: "hello", ExtraArgs: []string{"--model", "gemini-2.5-pro", "--yolo"}})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"--prompt", "hello", "--model", "gemini-2.5-pro", "--yolo"}
	if spec.Path != "gemini" || !reflect.DeepEqual(spec.Args, want) {
		t.Fatalf("got %q %#v, want gemini %#v", spec.Path, spec.Args, want)
	}
}

func TestBuildQwenCommand(t *testing.T) {
	t.Parallel()
	conv := EncodeConversation(map[string]string{"qwen": "jkl"})
	spec, err := BuildCommand(Request{Provider: ProviderQwen, CommandPath: "qwen", Prompt: "hello", Conversation: conv, ExtraArgs: []string{"--model", "qwen3-coder-plus"}})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"--resume", "jkl", "--prompt", "hello", "--model", "qwen3-coder-plus"}
	if spec.Path != "qwen" || !reflect.DeepEqual(spec.Args, want) {
		t.Fatalf("got %q %#v, want qwen %#v", spec.Path, spec.Args, want)
	}
}

func TestBuildGeminiAndQwenCommandsUseEnvOverrides(t *testing.T) {
	t.Setenv("A3_GEMINI_BIN", "/opt/bin/gemini")
	t.Setenv("A3_QWEN_BIN", "/opt/bin/qwen")

	tests := []struct {
		name     string
		provider Provider
		wantPath string
	}{
		{name: "gemini", provider: ProviderGemini, wantPath: "/opt/bin/gemini"},
		{name: "qwen", provider: ProviderQwen, wantPath: "/opt/bin/qwen"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			spec, err := BuildCommand(Request{Provider: tt.provider})
			if err != nil {
				t.Fatal(err)
			}
			if spec.Path != tt.wantPath {
				t.Fatalf("Path = %q, want %q", spec.Path, tt.wantPath)
			}
		})
	}
}

func TestBuildTestEchoCommand(t *testing.T) {
	t.Parallel()
	spec, err := BuildCommand(Request{Provider: ProviderTestEcho, CommandPath: "a3-testecho", TestEchoMode: "slow", ExtraArgs: []string{"x"}})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"slow", "x"}
	if spec.Path != "a3-testecho" || !reflect.DeepEqual(spec.Args, want) {
		t.Fatalf("got %q %#v, want a3-testecho %#v", spec.Path, spec.Args, want)
	}
}

func TestBuildCommandUsesExplicitCommandPath(t *testing.T) {
	t.Parallel()
	spec, err := BuildCommand(Request{Provider: ProviderTestEcho, CommandPath: "/tmp/a3-testecho"})
	if err != nil {
		t.Fatal(err)
	}
	if spec.Path != "/tmp/a3-testecho" {
		t.Fatalf("Path = %q, want explicit command path", spec.Path)
	}
}
