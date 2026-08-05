// Test overview:
//
// System under test: Claude provider command builder.
// These tests exercise prompt, resume, extra args, environment, and workdir mapping.
// The suite protects provider-specific CLI arguments from regressions.

package claude

import (
	"reflect"
	"strings"
	"testing"

	"github.com/grafana/a3/internal/providers"
)

func TestBuildConfiguresManagedStreamRuntime(t *testing.T) {
	t.Parallel()

	req := providers.Request{
		CommandPath:  "claude",
		Prompt:       "hello",
		Continuation: "abc",
		ExtraArgs:    []string{"--model", "sonnet"},
		Env:          []string{"ANTHROPIC_API_KEY=test"},
		Workdir:      "/tmp/project",
		Interactions: true,
	}
	spec, err := Build(req)
	if err != nil {
		t.Fatal(err)
	}

	wantArgs := []string{
		"--resume=abc",
		"--print",
		"--output-format", "stream-json",
		"--verbose",
		"--include-partial-messages",
		"--input-format", "stream-json",
		"--permission-prompt-tool", "stdio",
		"--permission-mode", "default",
		"--model", "sonnet",
	}
	if spec.Path != "claude" || !reflect.DeepEqual(spec.Args, wantArgs) {
		t.Fatalf("got %q %#v, want claude %#v", spec.Path, spec.Args, wantArgs)
	}
	if containsArgs(spec.Args, "--system-prompt", "") {
		t.Fatalf("Args = %#v, unexpectedly replace Claude Code's system prompt", spec.Args)
	}
	wantEnv := []string{"ANTHROPIC_API_KEY=test", "CLAUDECODE="}
	if !reflect.DeepEqual(spec.Env, wantEnv) {
		t.Fatalf("Env = %#v, want %#v", spec.Env, wantEnv)
	}
	if spec.Workdir != "/tmp/project" {
		t.Fatalf("Workdir = %q, want /tmp/project", spec.Workdir)
	}
}

func TestBuildUsesDontAskWhenInteractionsAreDenied(t *testing.T) {
	t.Parallel()

	spec, err := Build(providers.Request{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.Join(spec.Args, " "), "permission-prompt-tool") {
		t.Fatalf("Args = %#v, want no stdio permission callback", spec.Args)
	}
	if !containsArgs(spec.Args, "--permission-mode", "dontAsk") {
		t.Fatalf("Args = %#v, want --permission-mode dontAsk", spec.Args)
	}
}

func TestBuildRejectsManagedTransportArguments(t *testing.T) {
	t.Parallel()

	for _, arg := range []string{
		"-p", "--print", "--resume=private", "--output-format=text", "--verbose=false",
		"--system-prompt=x", "--include-partial-messages=false", "--input-format=text",
		"--permission-prompt-tool=x", "--permission-mode=bypassPermissions", "--continue",
		"--dangerously-skip-permissions", "-c", "-r=private",
	} {
		_, err := Build(providers.Request{ExtraArgs: []string{arg}})
		if err == nil || !strings.Contains(err.Error(), "managed by a3") {
			t.Errorf("Build(%q) error = %v, want managed-argument error", arg, err)
		}
	}
}

func containsArgs(args []string, want ...string) bool {
	for index := 0; index+len(want) <= len(args); index++ {
		if reflect.DeepEqual(args[index:index+len(want)], want) {
			return true
		}
	}
	return false
}

func TestParseOwnsClaudeStreamEvents(t *testing.T) {
	t.Parallel()

	event := Parse(`{"type":"stream_event","session_id":"session-1","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"hello"}}}`)
	if !event.Recognized || event.Continuation != "session-1" {
		t.Fatalf("event = %#v, want recognized session", event)
	}
	wantText := []providers.TextFragment{{ID: "agent", Delta: "hello"}}
	if !reflect.DeepEqual(event.Text, wantText) {
		t.Fatalf("text = %#v, want %#v", event.Text, wantText)
	}

	event = Parse(`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"tool-1","name":"Bash","input":{"command":"go test ./..."}}]}}`)
	wantActivities := []providers.Activity{{
		ID: "claude:tool-1", Kind: "command", Status: "running",
		Label: "go test ./...",
	}}
	if !reflect.DeepEqual(event.Activities, wantActivities) {
		t.Fatalf("activities = %#v, want %#v", event.Activities, wantActivities)
	}

	event = Parse(`{"type":"result","subtype":"error_during_execution","is_error":true,"result":"authentication failed"}`)
	if event.Err == nil || !strings.Contains(event.Err.Error(), "authentication failed") {
		t.Fatalf("error = %v, want authentication failure", event.Err)
	}
}

func TestParseDoesNotPublishNativeToolPayloads(t *testing.T) {
	t.Parallel()

	event := Parse(`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"tool-1","name":"Deploy","input":{"token":"secret-value","target":"production"}}]}}`)
	if len(event.Activities) != 1 {
		t.Fatalf("activities = %#v, want one", event.Activities)
	}
	if strings.Contains(event.Activities[0].Detail, "secret-value") || strings.Contains(event.Activities[0].Detail, `"token"`) {
		t.Fatalf("tool activity leaked native input: %#v", event.Activities[0])
	}

	event = Parse(`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"tool-1","content":{"token":"secret-response"}}]}}`)
	if len(event.Activities) != 1 {
		t.Fatalf("activities = %#v, want one", event.Activities)
	}
	if strings.Contains(event.Activities[0].Detail, "secret-response") || strings.Contains(event.Activities[0].Detail, `"token"`) {
		t.Fatalf("tool result activity leaked native content: %#v", event.Activities[0])
	}
}
