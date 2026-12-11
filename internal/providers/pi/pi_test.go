// Test overview:
//
// System under test: Pi provider command builder.
// These tests exercise RPC mode, session, extra args, and managed transport flag rejection.
// The suite protects a3's Pi RPC transport contract from provider flag regressions.

package pi

import (
	"reflect"
	"strings"
	"testing"

	"github.com/grafana/a3/internal/providers"
)

func TestBuildAddsRPCModeSessionAndExtraArgs(t *testing.T) {
	t.Parallel()

	req := providers.Request{
		CommandPath:  "pi",
		Prompt:       "hello",
		Continuation: "session-123",
		ExtraArgs:    []string{"--provider", "anthropic", "--model", "claude-sonnet-4-5"},
	}
	spec, err := Build(req)
	if err != nil {
		t.Fatal(err)
	}

	wantArgs := []string{"--mode", "rpc", "--session", "session-123", "--provider", "anthropic", "--model", "claude-sonnet-4-5"}
	if spec.Path != "pi" || !reflect.DeepEqual(spec.Args, wantArgs) {
		t.Fatalf("got %q %#v, want pi %#v", spec.Path, spec.Args, wantArgs)
	}
}

func TestParseOwnsPiStreamEvents(t *testing.T) {
	t.Parallel()

	event := Parse(`{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"hello"}}`)
	wantText := []providers.TextFragment{{ID: "agent", Delta: "hello"}}
	if !event.Recognized || !reflect.DeepEqual(event.Text, wantText) {
		t.Fatalf("event = %#v, want text %#v", event, wantText)
	}
	event = Parse(`{"type":"tool_execution_start","toolCallId":"tool-1","toolName":"bash","args":{"command":"go test ./..."}}`)
	wantActivity := []providers.Activity{{ID: "pi:tool-1", Tool: "bash", Kind: "command", Status: "running", Label: "go test ./...", Detail: `{"command":"go test ./..."}`}}
	if !reflect.DeepEqual(event.Activities, wantActivity) {
		t.Fatalf("activities = %#v, want %#v", event.Activities, wantActivity)
	}
}

func TestBuildRejectsTransportOverrides(t *testing.T) {
	t.Parallel()

	for _, args := range [][]string{{"--mode", "json"}, {"--mode=print"}, {"--print"}, {"-p"}} {
		_, err := Build(providers.Request{ExtraArgs: args})
		if err == nil || !strings.Contains(err.Error(), "pi transport flag") {
			t.Fatalf("args %q: err = %v, want pi transport flag error", args, err)
		}
	}
}

func TestParseIgnoresSystemMessagesWithStringContent(t *testing.T) {
	event := Parse(`{"type":"message_end","message":{"role":"system","content":"","sections":{"preamble":"x"}}}`)
	if !event.Recognized {
		t.Fatal("Pi 1.x system messages must be recognized, not echoed as text")
	}
	if len(event.Text) != 0 {
		t.Fatalf("system message produced text: %+v", event.Text)
	}
}

func TestParseReadsAssistantStringContent(t *testing.T) {
	event := Parse(`{"type":"message_end","message":{"role":"assistant","content":"done"}}`)
	if len(event.Text) != 1 || event.Text[0].Text != "done" {
		t.Fatalf("text = %+v, want one fragment with done", event.Text)
	}
}

func TestParseReadsThinkingDeltas(t *testing.T) {
	event := Parse(`{"type":"message_update","assistantMessageEvent":{"type":"thinking_delta","contentIndex":1,"delta":"Check the file"}}`)
	if len(event.Reasoning) != 1 || event.Reasoning[0].ID != "thinking-1" || event.Reasoning[0].Delta != "Check the file" {
		t.Fatalf("reasoning = %+v, want one thinking-1 fragment", event.Reasoning)
	}
	if len(event.Text) != 0 {
		t.Fatalf("thinking produced text: %+v", event.Text)
	}
}

func TestRuntimeReadsStringContentAndStillFailsOnAssistantErrors(t *testing.T) {
	var failures []error
	runtime := NewRuntime(discardInput{}, RuntimeCallbacks{Error: func(err error) { failures = append(failures, err) }})

	runtime.HandleLine(`{"type":"message_end","message":{"role":"user","content":"hi"}}`)
	if len(failures) != 0 {
		t.Fatalf("user message with string content failed the run: %v", failures)
	}

	runtime.HandleLine(`{"type":"message_end","message":{"role":"assistant","content":[],"stopReason":"error","errorMessage":"no sign-in"}}`)
	if len(failures) != 1 || failures[0].Error() != "pi rpc assistant: no sign-in" {
		t.Fatalf("failures = %v, want the assistant error", failures)
	}
}

func TestRuntimeDropsTheStackFromAssistantErrors(t *testing.T) {
	var failures []error
	runtime := NewRuntime(discardInput{}, RuntimeCallbacks{Error: func(err error) { failures = append(failures, err) }})

	runtime.HandleLine(`{"type":"message_end","message":{"role":"assistant","content":[],"stopReason":"error","errorMessage":"OAuth refresh failed: status=400; stack=Error: HTTP request failed\\n    at postJson (anthropic.js:75:6061)"}}`)
	if len(failures) != 1 || failures[0].Error() != "pi rpc assistant: OAuth refresh failed: status=400" {
		t.Fatalf("failures = %v, want the error without its stack", failures)
	}
}

func TestRuntimeReportsContextUsageWithTheModelWindow(t *testing.T) {
	var reports []providers.ContextUsage
	runtime := NewRuntime(discardInput{}, RuntimeCallbacks{ContextUsage: func(usage providers.ContextUsage) { reports = append(reports, usage) }})

	runtime.HandleLine(`{"type":"message_end","message":{"role":"assistant","content":[],"usage":{"input":100,"cacheRead":900,"cacheWrite":0,"output":50,"totalTokens":1050}}}`)
	if err := runtime.FinishInput(); err != nil {
		t.Fatalf("FinishInput() error = %v", err)
	}
	runtime.HandleLine(`{"type":"response","id":"a3-rpc-1","command":"get_state","success":true,"data":{"sessionId":"s1","model":{"contextWindow":200000}}}`)

	want := []providers.ContextUsage{{Used: 1050, Input: 1000}, {Used: 1050, Input: 1000, Limit: 200000}}
	if !reflect.DeepEqual(reports, want) {
		t.Fatalf("reports = %+v, want %+v", reports, want)
	}
}

type discardInput struct{}

func (discardInput) Write(p []byte) (int, error) { return len(p), nil }
func (discardInput) Close() error                { return nil }
