package grafanaassistant

import (
	"reflect"
	"strings"
	"testing"

	"github.com/grafana/a3/internal/providers"
)

func TestBuildUsesGCXAssistantJSONStream(t *testing.T) {
	t.Parallel()

	spec, err := Build(providers.Request{
		CommandPath:  "/opt/bin/gcx",
		Prompt:       "-check firing alerts",
		Workdir:      "/workspace",
		Continuation: "context/abc+123==",
		ExtraArgs:    []string{"--timeout", "42", "--context", "production"},
		Env:          []string{"GCX_LOG_LEVEL=debug"},
	})
	if err != nil {
		t.Fatal(err)
	}
	wantArgs := []string{
		"assistant", "prompt",
		"--agent-id", "grafana_assistant_cli",
		"--json",
		"--context-id", "context/abc+123==",
		"--timeout", "42",
		"--context", "production",
		"--", "-check firing alerts",
	}
	if spec.Path != "/opt/bin/gcx" || !reflect.DeepEqual(spec.Args, wantArgs) {
		t.Fatalf("Build = %q %#v, want /opt/bin/gcx %#v", spec.Path, spec.Args, wantArgs)
	}
	if spec.Workdir != "/workspace" {
		t.Fatalf("Workdir = %q, want /workspace", spec.Workdir)
	}
	if !reflect.DeepEqual(spec.Env, []string{"GCX_LOG_LEVEL=debug"}) {
		t.Fatalf("Env = %#v", spec.Env)
	}
}

func TestBuildUsesGCXEnvironmentOverride(t *testing.T) {
	t.Setenv("A3_GCX_BIN", "/custom/gcx")

	spec, err := Build(providers.Request{Prompt: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	if spec.Path != "/custom/gcx" {
		t.Fatalf("Path = %q, want /custom/gcx", spec.Path)
	}
	wantArgs := []string{"assistant", "prompt", "--agent-id", "grafana_assistant_cli", "--json", "--", "hello"}
	if !reflect.DeepEqual(spec.Args, wantArgs) {
		t.Fatalf("Args = %#v, want %#v", spec.Args, wantArgs)
	}
}

func TestBuildRejectsManagedTransportArguments(t *testing.T) {
	t.Parallel()

	for _, arg := range []string{
		"--agent", "--agent=false", "--agent-id", "--agent-id=grafana_dashboarding",
		"--json", "--json=false", "--no-stream", "--continue",
		"--context-id", "--context-id=shared", "--",
	} {
		t.Run(arg, func(t *testing.T) {
			t.Parallel()

			_, err := Build(providers.Request{Prompt: "hello", ExtraArgs: []string{arg}})
			if err == nil || !strings.Contains(err.Error(), "managed by a3") {
				t.Fatalf("Build(%q) error = %v, want managed transport error", arg, err)
			}
		})
	}
}

func TestParseGCXAssistantEvents(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		line string
		want providers.StreamEvent
	}{
		{
			name: "working status publishes continuation",
			line: `{"type":"status","taskId":"task-1","contextId":"ctx-1","state":"working"}`,
			want: providers.StreamEvent{Recognized: true, Continuation: "ctx-1"},
		},
		{
			name: "message is one complete assistant fragment",
			line: `{"type":"message","taskId":"task-1","contextId":"ctx-1","text":"Alert A is firing."}`,
			want: providers.StreamEvent{
				Recognized:   true,
				Continuation: "ctx-1",
				Text: []providers.TextFragment{{
					ID: "task-1", Text: "Alert A is firing.", Complete: true,
				}},
			},
		},
		{
			name: "tool call is recognized without misleading activity",
			line: `{"type":"tool_call","taskId":"task-1","contextId":"ctx-1","toolName":"query_prometheus"}`,
			want: providers.StreamEvent{Recognized: true, Continuation: "ctx-1"},
		},
		{
			name: "approval is recognized without an interaction",
			line: `{"type":"approval","taskId":"task-1","contextId":"ctx-1","toolName":"write_dashboard"}`,
			want: providers.StreamEvent{Recognized: true, Continuation: "ctx-1"},
		},
		{
			name: "completed status",
			line: `{"type":"status","taskId":"task-1","contextId":"ctx-1","state":"completed","final":true}`,
			want: providers.StreamEvent{Recognized: true, Continuation: "ctx-1"},
		},
		{
			name: "agent wrapped message",
			line: `{"type":"gcx.stream_event","schema_version":"1","event":"message","taskId":"task-1","contextId":"ctx-1","text":"wrapped"}`,
			want: providers.StreamEvent{
				Recognized:   true,
				Continuation: "ctx-1",
				Text:         []providers.TextFragment{{ID: "task-1", Text: "wrapped", Complete: true}},
			},
		},
		{
			name: "agent stream success",
			line: `{"type":"gcx.stream_end","schema_version":"1","ok":true}`,
			want: providers.StreamEvent{Recognized: true},
		},
		{
			name: "invalid JSON",
			line: `not json`,
			want: providers.StreamEvent{},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			got := Parse(test.line)
			if !reflect.DeepEqual(got, test.want) {
				t.Fatalf("Parse() = %#v, want %#v", got, test.want)
			}
		})
	}
}

func TestParseGCXAssistantFailures(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		name string
		line string
		want string
	}{
		{name: "stream error", line: `{"type":"error","error":"authentication failed"}`, want: "authentication failed"},
		{name: "failed status", line: `{"type":"status","state":"failed","error":"query failed"}`, want: "query failed"},
		{name: "canceled status", line: `{"type":"status","state":"canceled"}`, want: "canceled"},
		{name: "v1 error envelope", line: `{"type":"gcx.error","schema_version":"1","error":{"summary":"No authentication configured","exitCode":3}}`, want: "No authentication configured"},
		{name: "legacy error envelope", line: `{"error":{"summary":"Invalid configuration","exitCode":1,"details":"run gcx login"}}`, want: "Invalid configuration"},
		{name: "agent stream failure", line: `{"type":"gcx.stream_end","schema_version":"1","ok":false,"error":{"reason":"failed","summary":"request failed: boom","exitCode":1}}`, want: "request failed: boom"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			got := Parse(test.line)
			if !got.Recognized {
				t.Fatal("Recognized = false, want true")
			}
			if got.Err == nil || !strings.Contains(got.Err.Error(), test.want) {
				t.Fatalf("Err = %v, want %q", got.Err, test.want)
			}
		})
	}
}
