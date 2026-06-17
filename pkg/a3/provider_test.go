package a3

import (
	"reflect"
	"testing"
)

func TestBuildClaudeCommand(t *testing.T) {
	conv := EncodeConversation(map[string]string{"claude": "abc", "codex": "keep"})
	spec, err := BuildCommand(Request{Provider: ProviderClaude, Prompt: "hello", Conversation: conv, ExtraArgs: []string{"--model", "sonnet", "--json"}})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"-p", "hello", "--resume", "abc", "--model", "sonnet", "--json"}
	if spec.Path != "claude" || !reflect.DeepEqual(spec.Args, want) {
		t.Fatalf("got %q %#v, want claude %#v", spec.Path, spec.Args, want)
	}
}

func TestBuildCodexCommand(t *testing.T) {
	conv := EncodeConversation(map[string]string{"codex": "def"})
	spec, err := BuildCommand(Request{Provider: ProviderCodex, Prompt: "hello", Conversation: conv, ExtraArgs: []string{"--model", "gpt-5.5", "--json"}})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"exec", "--resume", "def", "--model", "gpt-5.5", "--json", "hello"}
	if spec.Path != "codex" || !reflect.DeepEqual(spec.Args, want) {
		t.Fatalf("got %q %#v, want codex %#v", spec.Path, spec.Args, want)
	}
}

func TestBuildOpencodeCommand(t *testing.T) {
	conv := EncodeConversation(map[string]string{"opencode": "ghi"})
	spec, err := BuildCommand(Request{Provider: ProviderOpencode, Prompt: "hello", Conversation: conv})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"run", "--session", "ghi", "hello"}
	if spec.Path != "opencode" || !reflect.DeepEqual(spec.Args, want) {
		t.Fatalf("got %q %#v, want opencode %#v", spec.Path, spec.Args, want)
	}
}

func TestBuildTestEchoCommand(t *testing.T) {
	spec, err := BuildCommand(Request{Provider: ProviderTestEcho, TestEchoMode: "slow", ExtraArgs: []string{"x"}})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"slow", "x"}
	if spec.Path != "a3-testecho" || !reflect.DeepEqual(spec.Args, want) {
		t.Fatalf("got %q %#v, want a3-testecho %#v", spec.Path, spec.Args, want)
	}
}
