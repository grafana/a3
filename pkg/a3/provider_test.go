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
