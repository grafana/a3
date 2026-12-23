// Test overview:
//
// System under test: provider command construction for supported a3 provider integrations.
// These tests exercise Claude, Codex, opencode, Gemini, Qwen, Pi, testecho, environment overrides, and explicit command paths.
// The suite protects provider CLI invocation contracts and native flag routing.

package a3

import (
	"reflect"
	"strings"
	"testing"
)

func TestRequestUsesContinuationField(t *testing.T) {
	t.Parallel()

	want := Continuation("provider=session")
	req := Request{Continuation: want}
	if req.Continuation != want {
		t.Fatalf("Continuation = %q, want %q", req.Continuation, want)
	}
}

func TestBuildClaudeCommand(t *testing.T) {
	t.Parallel()
	conv := Continuation("abc")
	spec, err := buildCommand(Request{Provider: Claude, CommandPath: "claude", Prompt: "hello", Continuation: conv, Model: "sonnet"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"--resume", "abc", "--print", "--output-format", "stream-json", "--verbose", "--include-partial-messages", "--input-format", "stream-json", "--permission-prompt-tool", "stdio", "--model", "sonnet"}
	if spec.Path != "claude" || !reflect.DeepEqual(spec.Args, want) {
		t.Fatalf("got %q %#v, want claude %#v", spec.Path, spec.Args, want)
	}
}

func TestBuildCursorCommand(t *testing.T) {
	t.Parallel()
	conv := Continuation("cursor-session")
	spec, err := buildCommand(Request{Provider: Cursor, CommandPath: "cursor-agent", Prompt: "hello", Continuation: conv, Model: "gpt-5", ExtraArgs: []string{"--fullscreen"}})
	if err != nil {
		t.Fatal(err)
	}
	// The prompt, session, and model travel over ACP rather than argv.
	want := []string{"--fullscreen", "acp"}
	if spec.Path != "cursor-agent" || !reflect.DeepEqual(spec.Args, want) {
		t.Fatalf("got %q %#v, want cursor-agent %#v", spec.Path, spec.Args, want)
	}
}

func TestBuildCursorCommandUsesEnvOverride(t *testing.T) {
	t.Setenv("A3_CURSOR_BIN", "/opt/bin/cursor-agent")

	spec, err := buildCommand(Request{Provider: Cursor})
	if err != nil {
		t.Fatal(err)
	}
	if spec.Path != "/opt/bin/cursor-agent" {
		t.Fatalf("Path = %q, want /opt/bin/cursor-agent", spec.Path)
	}
}

func TestBuildCodexCommand(t *testing.T) {
	t.Parallel()
	conv := Continuation("def")
	spec, err := buildCommand(Request{Provider: Codex, CommandPath: "codex", Prompt: "hello", Continuation: conv, ExtraArgs: []string{"-c", `model="gpt-5.5"`, "--enable", "feature"}})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"app-server", "--stdio", "-c", `model="gpt-5.5"`, "--enable", "feature"}
	if spec.Path != "codex" || !reflect.DeepEqual(spec.Args, want) {
		t.Fatalf("got %q %#v, want codex %#v", spec.Path, spec.Args, want)
	}
}

func TestBuildOpencodeCommand(t *testing.T) {
	t.Parallel()
	conv := Continuation("ghi")
	spec, err := buildCommand(Request{Provider: Opencode, CommandPath: "opencode", Prompt: "hello", Continuation: conv})
	if err != nil {
		t.Fatal(err)
	}
	// The prompt, session, and model travel over ACP rather than argv.
	want := []string{"acp"}
	if spec.Path != "opencode" || !reflect.DeepEqual(spec.Args, want) {
		t.Fatalf("got %q %#v, want opencode %#v", spec.Path, spec.Args, want)
	}
}

func TestBuildGeminiCommand(t *testing.T) {
	t.Parallel()
	spec, err := buildCommand(Request{Provider: Gemini, CommandPath: "gemini", Prompt: "hello", Model: "gemini-2.5-pro", ExtraArgs: []string{"--yolo"}})
	if err != nil {
		t.Fatal(err)
	}
	// The prompt, session, and model travel over ACP rather than argv.
	want := []string{"--acp", "--yolo"}
	if spec.Path != "gemini" || !reflect.DeepEqual(spec.Args, want) {
		t.Fatalf("got %q %#v, want gemini %#v", spec.Path, spec.Args, want)
	}
}

func TestBuildQwenCommand(t *testing.T) {
	t.Parallel()
	conv := Continuation("jkl")
	spec, err := buildCommand(Request{Provider: Qwen, CommandPath: "qwen", Prompt: "hello", Continuation: conv, Model: "qwen3-coder-plus"})
	if err != nil {
		t.Fatal(err)
	}
	// The prompt, session, and model travel over ACP rather than argv.
	want := []string{"--acp"}
	if spec.Path != "qwen" || !reflect.DeepEqual(spec.Args, want) {
		t.Fatalf("got %q %#v, want qwen %#v", spec.Path, spec.Args, want)
	}
}

func TestBuildPiCommand(t *testing.T) {
	t.Parallel()
	conv := Continuation("session-123")
	spec, err := buildCommand(Request{
		Provider:     Pi,
		CommandPath:  "pi",
		Prompt:       "hello",
		Continuation: conv,
		ExtraArgs:    []string{"--provider", "anthropic", "--model", "claude-sonnet-4-5"},
		Env:          []string{"ANTHROPIC_API_KEY=test"},
		Workdir:      "/tmp/project",
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"--mode", "rpc", "--session", "session-123", "--provider", "anthropic", "--model", "claude-sonnet-4-5"}
	if spec.Path != "pi" || !reflect.DeepEqual(spec.Args, want) {
		t.Fatalf("got %q %#v, want pi %#v", spec.Path, spec.Args, want)
	}
	if !reflect.DeepEqual(spec.Env, []string{"ANTHROPIC_API_KEY=test"}) {
		t.Fatalf("Env = %#v", spec.Env)
	}
	if spec.Workdir != "/tmp/project" {
		t.Fatalf("Workdir = %q, want /tmp/project", spec.Workdir)
	}
}

func TestBuildPiCommandRejectsTransportOverrides(t *testing.T) {
	t.Parallel()

	for _, args := range [][]string{{"--mode", "json"}, {"--mode=print"}, {"--print"}, {"-p"}} {
		_, err := buildCommand(Request{Provider: Pi, ExtraArgs: args})
		if err == nil || !strings.Contains(err.Error(), "pi transport flag") {
			t.Fatalf("args %q: err = %v, want pi transport flag error", args, err)
		}
	}
}

func TestBuildPiCommandAcceptsOpaqueNativeContinuation(t *testing.T) {
	t.Parallel()

	spec, err := buildCommand(Request{Provider: Pi, Continuation: "session/abc+123=="})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"--mode", "rpc", "--session", "session/abc+123=="}
	if !reflect.DeepEqual(spec.Args, want) {
		t.Fatalf("Args = %#v, want %#v", spec.Args, want)
	}
}

func TestBuildPiCommandUsesEnvOverride(t *testing.T) {
	t.Setenv("A3_PI_BIN", "/opt/bin/pi")

	spec, err := buildCommand(Request{Provider: Pi})
	if err != nil {
		t.Fatal(err)
	}
	if spec.Path != "/opt/bin/pi" {
		t.Fatalf("Path = %q, want /opt/bin/pi", spec.Path)
	}
}

func TestBuildGrafanaAssistantCommand(t *testing.T) {
	t.Parallel()

	spec, err := buildCommand(Request{
		Provider:     GrafanaAssistant,
		CommandPath:  "gcx",
		Prompt:       "What alerts are firing?",
		Continuation: "assistant-context",
		ExtraArgs:    []string{"--timeout", "60"},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"assistant", "prompt", "--agent-id", "grafana_assistant_cli", "--json",
		"--context-id", "assistant-context", "--timeout", "60", "--", "What alerts are firing?",
	}
	if spec.Path != "gcx" || !reflect.DeepEqual(spec.Args, want) {
		t.Fatalf("got %q %#v, want gcx %#v", spec.Path, spec.Args, want)
	}
}

func TestBuildGrafanaAssistantCommandRejectsModel(t *testing.T) {
	t.Parallel()

	_, err := buildCommand(Request{Provider: GrafanaAssistant, Model: "claude-sonnet"})
	if err == nil || !strings.Contains(err.Error(), "does not support model selection") {
		t.Fatalf("error = %v, want unsupported model selection", err)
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
		{name: "gemini", provider: Gemini, wantPath: "/opt/bin/gemini"},
		{name: "qwen", provider: Qwen, wantPath: "/opt/bin/qwen"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			spec, err := buildCommand(Request{Provider: tt.provider})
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
	spec, err := buildCommand(Request{Provider: TestEcho, CommandPath: "a3-testecho", ExtraArgs: []string{"slow", "x"}})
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
	spec, err := buildCommand(Request{Provider: TestEcho, CommandPath: "/tmp/a3-testecho"})
	if err != nil {
		t.Fatal(err)
	}
	if spec.Path != "/tmp/a3-testecho" {
		t.Fatalf("Path = %q, want explicit command path", spec.Path)
	}
}
