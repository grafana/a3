// Test overview:
//
// System under test: provider command construction for supported a3 provider integrations.
// These tests exercise Claude, Codex, opencode, Gemini, Qwen, Pi, testecho, environment overrides, and explicit command paths.
// The suite protects provider CLI invocation contracts and native flag routing.

package a3

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestRequestUsesExplicitConversationIDField(t *testing.T) {
	t.Parallel()

	want := ConversationID("provider=session")
	req := Request{ConversationID: want}
	if req.ConversationID != want {
		t.Fatalf("ConversationID = %q, want %q", req.ConversationID, want)
	}
}

func TestBuildClaudeCommand(t *testing.T) {
	t.Parallel()
	conv := EncodeConversation(map[string]string{"claude": "abc", "codex": "keep"})
	spec, err := buildCommand(Request{Provider: ProviderClaude, CommandPath: "claude", Prompt: "hello", ConversationID: conv, Model: "sonnet"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"-p", "hello", "--resume", "abc", "--output-format", "stream-json", "--verbose", "--include-partial-messages", "--model", "sonnet"}
	if spec.Path != "claude" || !reflect.DeepEqual(spec.Args, want) {
		t.Fatalf("got %q %#v, want claude %#v", spec.Path, spec.Args, want)
	}
}

func TestBuildCursorCommand(t *testing.T) {
	t.Parallel()
	conv := EncodeConversation(map[string]string{"cursor": "cursor-session"})
	spec, err := buildCommand(Request{Provider: ProviderCursor, CommandPath: "cursor-agent", Prompt: "hello", ConversationID: conv, Model: "gpt-5", ExtraArgs: []string{"--fullscreen"}})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"-p", "--force", "--output-format", "stream-json", "--stream-partial-output", "--resume", "cursor-session", "hello", "--model", "gpt-5", "--fullscreen"}
	if spec.Path != "cursor-agent" || !reflect.DeepEqual(spec.Args, want) {
		t.Fatalf("got %q %#v, want cursor-agent %#v", spec.Path, spec.Args, want)
	}
}

func TestBuildCursorCommandUsesEnvOverride(t *testing.T) {
	t.Setenv("A3_CURSOR_BIN", "/opt/bin/cursor-agent")

	spec, err := buildCommand(Request{Provider: ProviderCursor})
	if err != nil {
		t.Fatal(err)
	}
	if spec.Path != "/opt/bin/cursor-agent" {
		t.Fatalf("Path = %q, want /opt/bin/cursor-agent", spec.Path)
	}
}

func TestBuildCodexCommand(t *testing.T) {
	t.Parallel()
	conv := EncodeConversation(map[string]string{"codex": "def"})
	spec, err := buildCommand(Request{Provider: ProviderCodex, CommandPath: "codex", Prompt: "hello", ConversationID: conv, ExtraArgs: []string{"-c", `model="gpt-5.5"`, "--enable", "feature"}})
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
	conv := EncodeConversation(map[string]string{"opencode": "ghi"})
	spec, err := buildCommand(Request{Provider: ProviderOpencode, CommandPath: "opencode", Prompt: "hello", ConversationID: conv})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"run", "--session", "ghi", "--format", "json", "--", "hello"}
	if spec.Path != "opencode" || !reflect.DeepEqual(spec.Args, want) {
		t.Fatalf("got %q %#v, want opencode %#v", spec.Path, spec.Args, want)
	}
}

func TestBuildGeminiCommand(t *testing.T) {
	t.Parallel()
	spec, err := buildCommand(Request{Provider: ProviderGemini, CommandPath: "gemini", Prompt: "hello", Model: "gemini-2.5-pro", ExtraArgs: []string{"--yolo"}})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"--prompt", "hello", "--output-format", "stream-json", "--model", "gemini-2.5-pro", "--yolo"}
	if spec.Path != "gemini" || !reflect.DeepEqual(spec.Args, want) {
		t.Fatalf("got %q %#v, want gemini %#v", spec.Path, spec.Args, want)
	}
}

func TestBuildQwenCommand(t *testing.T) {
	t.Parallel()
	conv := EncodeConversation(map[string]string{"qwen": "jkl"})
	spec, err := buildCommand(Request{Provider: ProviderQwen, CommandPath: "qwen", Prompt: "hello", ConversationID: conv, Model: "qwen3-coder-plus"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"--resume", "jkl", "--prompt", "hello", "--output-format", "stream-json", "--include-partial-messages", "--model", "qwen3-coder-plus"}
	if spec.Path != "qwen" || !reflect.DeepEqual(spec.Args, want) {
		t.Fatalf("got %q %#v, want qwen %#v", spec.Path, spec.Args, want)
	}
}

func TestBuildPiCommand(t *testing.T) {
	t.Parallel()
	conv := EncodeConversation(map[string]string{"pi": "session-123", "codex": "keep"})
	spec, err := buildCommand(Request{
		Provider:       ProviderPi,
		CommandPath:    "pi",
		Prompt:         "hello",
		ConversationID: conv,
		ExtraArgs:      []string{"--provider", "anthropic", "--model", "claude-sonnet-4-5"},
		Env:            []string{"ANTHROPIC_API_KEY=test"},
		Workdir:        "/tmp/project",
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
		_, err := buildCommand(Request{Provider: ProviderPi, ExtraArgs: args})
		if err == nil || !strings.Contains(err.Error(), "pi transport flag") {
			t.Fatalf("args %q: err = %v, want pi transport flag error", args, err)
		}
	}
}

func TestBuildPiCommandRejectsInvalidConversation(t *testing.T) {
	t.Parallel()

	_, err := buildCommand(Request{Provider: ProviderPi, ConversationID: "%not-base64"})
	if !errors.Is(err, ErrInvalidConversationID) {
		t.Fatalf("err = %v, want ErrInvalidConversationID", err)
	}
}

func TestBuildPiCommandUsesEnvOverride(t *testing.T) {
	t.Setenv("A3_PI_BIN", "/opt/bin/pi")

	spec, err := buildCommand(Request{Provider: ProviderPi})
	if err != nil {
		t.Fatal(err)
	}
	if spec.Path != "/opt/bin/pi" {
		t.Fatalf("Path = %q, want /opt/bin/pi", spec.Path)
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
	spec, err := buildCommand(Request{Provider: ProviderTestEcho, CommandPath: "a3-testecho", ExtraArgs: []string{"slow", "x"}})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"slow", "x"}
	if spec.Path != "a3-testecho" || !reflect.DeepEqual(spec.Args, want) {
		t.Fatalf("got %q %#v, want a3-testecho %#v", spec.Path, spec.Args, want)
	}
}

func TestBuildCommandWrapsWithO11y(t *testing.T) {
	t.Parallel()
	conv := EncodeConversation(map[string]string{"claude": "abc"})
	tests := []struct {
		name     string
		req      Request
		wantArgs []string
	}{
		{
			name:     "claude forwards prompt, resume, and native flags after the separator",
			req:      Request{Provider: ProviderClaude, CommandPath: "claude", Prompt: "hello", ConversationID: conv, Model: "sonnet", Env: []string{"AGENTO11Y_ENDPOINT=x"}, O11y: O11y{Enabled: true}},
			wantArgs: []string{"claude", "--", "-p", "hello", "--resume", "abc", "--output-format", "stream-json", "--verbose", "--include-partial-messages", "--model", "sonnet"},
		},
		{
			name:     "codex keeps the app-server transport",
			req:      Request{Provider: ProviderCodex, CommandPath: "codex", Prompt: "hello", O11y: O11y{Enabled: true}},
			wantArgs: []string{"codex", "--", "app-server", "--stdio"},
		},
		{
			name:     "opencode keeps the run subcommand",
			req:      Request{Provider: ProviderOpencode, CommandPath: "opencode", Prompt: "hi", O11y: O11y{Enabled: true}},
			wantArgs: []string{"opencode", "--", "run", "--format", "json", "--", "hi"},
		},
		{
			name:     "pi keeps rpc mode without prompt argv",
			req:      Request{Provider: ProviderPi, CommandPath: "pi", Prompt: "hi", O11y: O11y{Enabled: true}},
			wantArgs: []string{"pi", "--", "--mode", "rpc"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			spec, err := buildCommand(tt.req)
			if err != nil {
				t.Fatal(err)
			}
			if spec.Path != "agento11y" {
				t.Fatalf("Path = %q, want agento11y", spec.Path)
			}
			if !reflect.DeepEqual(spec.Args, tt.wantArgs) {
				t.Fatalf("Args = %#v, want %#v", spec.Args, tt.wantArgs)
			}
			if !reflect.DeepEqual(spec.Env, tt.req.Env) {
				t.Fatalf("Env = %#v, want %#v", spec.Env, tt.req.Env)
			}
		})
	}
}

func TestBuildCommandO11yForwardsTags(t *testing.T) {
	t.Parallel()
	spec, err := buildCommand(Request{
		Provider:    ProviderClaude,
		CommandPath: "claude",
		Prompt:      "hi",
		O11y:        O11y{Enabled: true, Tags: []string{"project=hackathon", "team=ai"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Tags are launcher-side flags and must precede the `--` separator.
	want := []string{"claude", "--tag", "project=hackathon", "--tag", "team=ai", "--", "-p", "hi", "--output-format", "stream-json", "--verbose", "--include-partial-messages"}
	if !reflect.DeepEqual(spec.Args, want) {
		t.Fatalf("Args = %#v, want %#v", spec.Args, want)
	}
}

func TestBuildCommandO11yRejectsInvalidTag(t *testing.T) {
	t.Parallel()
	for _, tag := range []string{"noequals", "=novalue"} {
		_, err := buildCommand(Request{Provider: ProviderClaude, CommandPath: "claude", Prompt: "hi", O11y: O11y{Enabled: true, Tags: []string{tag}}})
		if !errors.Is(err, ErrO11yInvalidTag) {
			t.Fatalf("tag %q: err = %v, want ErrO11yInvalidTag", tag, err)
		}
	}
}

func TestBuildCommandO11yTagsRequireWrapping(t *testing.T) {
	t.Parallel()
	_, err := buildCommand(Request{Provider: ProviderClaude, CommandPath: "claude", Prompt: "hi", O11y: O11y{Tags: []string{"project=x"}}})
	if !errors.Is(err, ErrO11yTagsWithoutWrap) {
		t.Fatalf("err = %v, want ErrO11yTagsWithoutWrap", err)
	}
}

func TestBuildCommandO11yUsesBinOverride(t *testing.T) {
	t.Setenv("A3_O11Y_BIN", "/opt/bin/agento11y")
	spec, err := buildCommand(Request{Provider: ProviderClaude, CommandPath: "claude", Prompt: "hi", O11y: O11y{Enabled: true}})
	if err != nil {
		t.Fatal(err)
	}
	if spec.Path != "/opt/bin/agento11y" {
		t.Fatalf("Path = %q, want /opt/bin/agento11y", spec.Path)
	}
}

func TestBuildCommandO11yRejectsUnsupportedProvider(t *testing.T) {
	t.Parallel()
	for _, provider := range []Provider{ProviderGemini, ProviderQwen, ProviderTestEcho} {
		_, err := buildCommand(Request{Provider: provider, CommandPath: "x", Prompt: "hi", O11y: O11y{Enabled: true}})
		if !errors.Is(err, ErrO11yUnsupportedProvider) {
			t.Fatalf("provider %s: err = %v, want ErrO11yUnsupportedProvider", provider, err)
		}
	}
}

func TestBuildCommandO11yRejectsUnknownBackend(t *testing.T) {
	t.Parallel()

	_, err := buildCommand(Request{
		Provider:    ProviderClaude,
		CommandPath: "claude",
		Prompt:      "hi",
		O11y:        O11y{Enabled: true, Backend: O11yBackend("custom")},
	})
	if !errors.Is(err, ErrUnknownO11yBackend) {
		t.Fatalf("err = %v, want ErrUnknownO11yBackend", err)
	}
}

func TestBuildCommandUsesExplicitCommandPath(t *testing.T) {
	t.Parallel()
	spec, err := buildCommand(Request{Provider: ProviderTestEcho, CommandPath: "/tmp/a3-testecho"})
	if err != nil {
		t.Fatal(err)
	}
	if spec.Path != "/tmp/a3-testecho" {
		t.Fatalf("Path = %q, want explicit command path", spec.Path)
	}
}
