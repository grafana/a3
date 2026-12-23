// Test overview:
//
// System under test: the shared Agent Client Protocol runtime.
// These tests exercise the handshake, session lifecycle, prompt sequencing,
// stream mapping, cancellation, and terminal settlement.
// The suite protects every ACP provider from protocol regressions.

package acp

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestStartInitializesWithClientCapabilities(t *testing.T) {
	t.Parallel()

	stdin := &recordingWriteCloser{}
	runtime := NewRuntime(stdin, Config{Agent: "gemini"}, Callbacks{})

	if err := runtime.Start(); err != nil {
		t.Fatal(err)
	}
	assertRequest(t, stdin.line(0), 1, "initialize", map[string]any{
		"protocolVersion": float64(1),
		"clientCapabilities": map[string]any{
			"auth": map[string]any{},
			"fs":   map[string]any{},
		},
	})
}

func TestNewSessionCarriesWorkdirThenPromptsOnce(t *testing.T) {
	t.Parallel()

	stdin := &recordingWriteCloser{}
	continuations := make(chan string, 1)
	runtime := NewRuntime(stdin, Config{Agent: "gemini", Prompt: "review", Workdir: "/repo"}, Callbacks{
		Continuation: func(id string) error { continuations <- id; return nil },
	})

	if err := runtime.Start(); err != nil {
		t.Fatal(err)
	}
	runtime.HandleLine(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1,"agentCapabilities":{}}}`)
	assertRequest(t, stdin.line(1), 2, "session/new", map[string]any{
		"cwd":        "/repo",
		"mcpServers": []any{},
	})

	runtime.HandleLine(`{"jsonrpc":"2.0","id":2,"result":{"sessionId":"ses_1"}}`)
	if got := <-continuations; got != "ses_1" {
		t.Fatalf("continuation = %q, want ses_1", got)
	}
	assertRequest(t, stdin.line(2), 3, "session/prompt", map[string]any{
		"sessionId": "ses_1",
		"prompt":    []any{map[string]any{"type": "text", "text": "review"}},
	})
	if got := stdin.lineNow(3); got != "" {
		t.Fatalf("unexpected extra write: %s", got)
	}
}

func TestContinuationLoadsSessionAndSuppressesReplay(t *testing.T) {
	t.Parallel()

	stdin := &recordingWriteCloser{}
	text := make(chan Text, 4)
	runtime := NewRuntime(stdin, Config{Agent: "opencode", Prompt: "next", Workdir: "/repo", Session: "ses_9"}, Callbacks{
		Text: func(event Text) { text <- event },
	})

	if err := runtime.Start(); err != nil {
		t.Fatal(err)
	}
	runtime.HandleLine(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1,"agentCapabilities":{"loadSession":true}}}`)
	assertRequest(t, stdin.line(1), 2, "session/load", map[string]any{
		"sessionId":  "ses_9",
		"cwd":        "/repo",
		"mcpServers": []any{},
	})

	// session/load replays history before it returns. Replayed content must not
	// re-enter the caller's stream.
	runtime.HandleLine(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"ses_9","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"old"}}}}`)
	runtime.HandleLine(`{"jsonrpc":"2.0","id":2,"result":null}`)
	runtime.HandleLine(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"ses_9","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"new"}}}}`)

	got := <-text
	if got.Delta != "new" {
		t.Fatalf("first delivered delta = %q, want new", got.Delta)
	}
	select {
	case extra := <-text:
		t.Fatalf("unexpected replayed text %q", extra.Delta)
	default:
	}
}

func TestSessionWithoutLoadCapabilityStartsFreshSession(t *testing.T) {
	t.Parallel()

	stdin := &recordingWriteCloser{}
	runtime := NewRuntime(stdin, Config{Agent: "cursor", Workdir: "/repo", Session: "chat-1"}, Callbacks{})

	if err := runtime.Start(); err != nil {
		t.Fatal(err)
	}
	runtime.HandleLine(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1,"agentCapabilities":{"loadSession":false}}}`)
	assertRequest(t, stdin.line(1), 2, "session/new", map[string]any{
		"cwd":        "/repo",
		"mcpServers": []any{},
	})
}

func TestModelIsAppliedBeforeTheFirstPrompt(t *testing.T) {
	t.Parallel()

	stdin := &recordingWriteCloser{}
	runtime := NewRuntime(stdin, Config{Agent: "opencode", Prompt: "go", Model: "anthropic/claude-haiku-4-5"}, Callbacks{})

	if err := runtime.Start(); err != nil {
		t.Fatal(err)
	}
	runtime.HandleLine(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1}}`)
	stdin.line(1)
	runtime.HandleLine(`{"jsonrpc":"2.0","id":2,"result":{"sessionId":"ses_1","configOptions":[{"type":"select","id":"model","name":"Model","category":"model","currentValue":"default","options":[{"name":"Claude Haiku","value":"anthropic/claude-haiku-4-5"}]}]}}`)
	assertRequest(t, stdin.line(2), 3, "session/set_config_option", map[string]any{
		"sessionId": "ses_1",
		"configId":  "model",
		"value":     "anthropic/claude-haiku-4-5",
	})
	if got := stdin.lineNow(3); got != "" {
		t.Fatalf("prompt sent before the model was applied: %s", got)
	}

	runtime.HandleLine(`{"jsonrpc":"2.0","id":3,"result":null}`)
	assertRequest(t, stdin.line(3), 4, "session/prompt", map[string]any{
		"sessionId": "ses_1",
		"prompt":    []any{map[string]any{"type": "text", "text": "go"}},
	})
}

func TestUnsupportedModelFailsTheRun(t *testing.T) {
	t.Parallel()

	stdin := &recordingWriteCloser{}
	failures := make(chan error, 1)
	runtime := NewRuntime(stdin, Config{Agent: "cursor", Prompt: "go", Model: "sonnet-4"}, Callbacks{
		Error: func(err error) { failures <- err },
	})

	if err := runtime.Start(); err != nil {
		t.Fatal(err)
	}
	runtime.HandleLine(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1}}`)
	stdin.line(1)
	runtime.HandleLine(`{"jsonrpc":"2.0","id":2,"result":{"sessionId":"ses_1","configOptions":[{"type":"select","id":"model","name":"Model","category":"model","currentValue":"default","options":[]}]}}`)
	stdin.line(2)
	runtime.HandleLine(`{"jsonrpc":"2.0","id":3,"error":{"code":-32601,"message":"Method not found"}}`)

	err := <-failures
	if !strings.Contains(err.Error(), "cursor") || !strings.Contains(err.Error(), "sonnet-4") {
		t.Fatalf("error = %v, want the agent and model named", err)
	}
}

func TestAuthenticatesOnceWhenSessionCreationRequiresIt(t *testing.T) {
	t.Parallel()

	stdin := &recordingWriteCloser{}
	runtime := NewRuntime(stdin, Config{Agent: "cursor", Prompt: "go"}, Callbacks{})

	if err := runtime.Start(); err != nil {
		t.Fatal(err)
	}
	runtime.HandleLine(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1,"authMethods":[{"id":"cursor_login","name":"Cursor Login"}]}}`)
	stdin.line(1)
	runtime.HandleLine(`{"jsonrpc":"2.0","id":2,"error":{"code":-32000,"message":"Authentication required"}}`)
	assertRequest(t, stdin.line(2), 3, "authenticate", map[string]any{"methodId": "cursor_login"})

	runtime.HandleLine(`{"jsonrpc":"2.0","id":3,"result":null}`)
	assertRequest(t, stdin.line(3), 4, "session/new", map[string]any{
		"cwd":        "",
		"mcpServers": []any{},
	})
}

func TestSessionFailureSurvivesAFailedAuthenticationAttempt(t *testing.T) {
	t.Parallel()

	stdin := &recordingWriteCloser{}
	failures := make(chan error, 1)
	runtime := NewRuntime(stdin, Config{Agent: "gemini", Prompt: "go"}, Callbacks{
		Error: func(err error) { failures <- err },
	})

	if err := runtime.Start(); err != nil {
		t.Fatal(err)
	}
	runtime.HandleLine(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1,"authMethods":[{"id":"gemini-api-key"}]}}`)
	stdin.line(1)
	runtime.HandleLine(`{"jsonrpc":"2.0","id":2,"error":{"code":-32000,"message":"Gemini API key is missing"}}`)
	stdin.line(2)
	runtime.HandleLine(`{"jsonrpc":"2.0","id":3,"error":{"code":-32000,"message":"no API key configured"}}`)

	err := <-failures
	if !strings.Contains(err.Error(), "Gemini API key is missing") {
		t.Fatalf("error = %v, want the original session failure", err)
	}
}

func TestSessionFailsWithoutAnAuthenticationMethod(t *testing.T) {
	t.Parallel()

	stdin := &recordingWriteCloser{}
	failures := make(chan error, 1)
	runtime := NewRuntime(stdin, Config{Agent: "qwen", Prompt: "go"}, Callbacks{
		Error: func(err error) { failures <- err },
	})

	if err := runtime.Start(); err != nil {
		t.Fatal(err)
	}
	runtime.HandleLine(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1}}`)
	stdin.line(1)
	runtime.HandleLine(`{"jsonrpc":"2.0","id":2,"error":{"code":-32000,"message":"workspace not trusted"}}`)

	err := <-failures
	if !strings.Contains(err.Error(), "workspace not trusted") {
		t.Fatalf("error = %v, want the session failure", err)
	}
	if got := stdin.lineNow(2); got != "" {
		t.Fatalf("unexpected write after the session failed: %s", got)
	}
}

func TestSessionUpdatesBecomeTextAndActivities(t *testing.T) {
	t.Parallel()

	stdin := &recordingWriteCloser{}
	var (
		mu         sync.Mutex
		text       []Text
		activities []Activity
		updates    = make(chan struct{}, 8)
	)
	runtime := NewRuntime(stdin, Config{Agent: "gemini"}, Callbacks{
		Text: func(event Text) { mu.Lock(); text = append(text, event); mu.Unlock(); updates <- struct{}{} },
		Activity: func(event Activity) {
			mu.Lock()
			activities = append(activities, event)
			mu.Unlock()
			updates <- struct{}{}
		},
	})
	startSession(t, runtime, stdin)

	for _, line := range []string{
		`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"ses_1","update":{"sessionUpdate":"agent_message_chunk","messageId":"msg_1","content":{"type":"text","text":"hello "}}}}`,
		`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"ses_1","update":{"sessionUpdate":"agent_message_chunk","messageId":"msg_1","content":{"type":"text","text":"world"}}}}`,
		`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"ses_1","update":{"sessionUpdate":"agent_thought_chunk","content":{"type":"text","text":"thinking"}}}}`,
		`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"ses_1","update":{"sessionUpdate":"tool_call","toolCallId":"call_1","title":"bash","kind":"execute","status":"pending","rawInput":{"command":"go test ./..."}}}}`,
		`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"ses_1","update":{"sessionUpdate":"tool_call_update","toolCallId":"call_1","status":"completed","title":"go test ./..."}}}`,
		`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"ses_1","update":{"sessionUpdate":"plan","entries":[{"content":"Read the code","priority":"high","status":"in_progress"},{"content":"Fix it","priority":"medium","status":"pending"}]}}}`,
		`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"ses_1","update":{"sessionUpdate":"user_message_chunk","content":{"type":"text","text":"ignored"}}}}`,
		`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"ses_1","update":{"sessionUpdate":"available_commands_update","availableCommands":[]}}}`,
	} {
		runtime.HandleLine(line)
	}
	for range 6 {
		<-updates
	}

	mu.Lock()
	defer mu.Unlock()
	wantText := []Text{{ID: "msg_1", Delta: "hello "}, {ID: "msg_1", Delta: "world"}}
	if !reflect.DeepEqual(text, wantText) {
		t.Fatalf("text = %#v, want %#v", text, wantText)
	}
	wantActivities := []Activity{
		{ID: "thought", Kind: "reasoning", Status: "running", Label: "Reasoning", Detail: "thinking"},
		{ID: "call_1", Tool: "execute", Kind: "command", Status: "running", Label: "bash", Detail: `{"command":"go test ./..."}`},
		{ID: "call_1", Tool: "execute", Kind: "command", Status: "completed", Label: "go test ./..."},
		{ID: "plan", Kind: "plan", Status: "running", Label: "Read the code", Detail: "Read the code, Fix it"},
	}
	if len(activities) > 0 {
		activities[len(activities)-1].Steps = nil
	}
	if !reflect.DeepEqual(activities, wantActivities) {
		t.Fatalf("activities = %#v, want %#v", activities, wantActivities)
	}
}

func TestToolCallKindsMapToNeutralActivityKinds(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		native string
		want   string
	}{
		{native: "execute", want: "command"},
		{native: "edit", want: "file-change"},
		{native: "delete", want: "file-change"},
		{native: "move", want: "file-change"},
		{native: "fetch", want: "web-search"},
		{native: "think", want: "reasoning"},
		{native: "read", want: "tool"},
		{native: "search", want: "tool"},
		{native: "switch_mode", want: "tool"},
		{native: "", want: "tool"},
		{native: "surprise", want: "tool"},
	} {
		t.Run(test.native, func(t *testing.T) {
			t.Parallel()
			if got := activityKind(test.native); got != test.want {
				t.Fatalf("activityKind(%q) = %q, want %q", test.native, got, test.want)
			}
		})
	}
}

func TestPromptResultCompletesTheTurnOnlyAfterInputFinishes(t *testing.T) {
	t.Parallel()

	stdin := &recordingWriteCloser{}
	completions := make(chan Completion, 1)
	runtime := NewRuntime(stdin, Config{Agent: "gemini", Prompt: "first"}, Callbacks{
		Complete: func(completion Completion) { completions <- completion },
	})
	startSession(t, runtime, stdin)

	runtime.HandleLine(`{"jsonrpc":"2.0","id":3,"result":{"stopReason":"end_turn"}}`)
	select {
	case completion := <-completions:
		t.Fatalf("completed while input remained open: %#v", completion)
	default:
	}
	if runtime.Completed() {
		t.Fatal("Completed = true while input remained open")
	}

	if err := runtime.FinishInput(); err != nil {
		t.Fatal(err)
	}
	completion := <-completions
	if completion.Status != "completed" || completion.Err != nil {
		t.Fatalf("completion = %#v, want completed", completion)
	}
	if !runtime.Completed() {
		t.Fatal("Completed = false after the turn settled")
	}
	if !stdin.closed() {
		t.Fatal("stdin remains open after the turn settled")
	}
}

func TestFinishInputBeforeThePromptResultSettlesOnce(t *testing.T) {
	t.Parallel()

	stdin := &recordingWriteCloser{}
	completions := make(chan Completion, 2)
	runtime := NewRuntime(stdin, Config{Agent: "gemini", Prompt: "first"}, Callbacks{
		Complete: func(completion Completion) { completions <- completion },
	})
	startSession(t, runtime, stdin)

	if err := runtime.FinishInput(); err != nil {
		t.Fatal(err)
	}
	select {
	case completion := <-completions:
		t.Fatalf("completed while the prompt was in flight: %#v", completion)
	default:
	}

	runtime.HandleLine(`{"jsonrpc":"2.0","id":3,"result":{"stopReason":"end_turn"}}`)
	if completion := <-completions; completion.Status != "completed" {
		t.Fatalf("completion = %#v, want completed", completion)
	}
	runtime.HandleLine(`{"jsonrpc":"2.0","id":3,"result":{"stopReason":"end_turn"}}`)
	select {
	case completion := <-completions:
		t.Fatalf("second completion %#v", completion)
	default:
	}
}

func TestFollowUpPromptsAreSentOneAtATime(t *testing.T) {
	t.Parallel()

	stdin := &recordingWriteCloser{}
	runtime := NewRuntime(stdin, Config{Agent: "gemini", Prompt: "first"}, Callbacks{})
	startSession(t, runtime, stdin)

	if err := runtime.Send(context.Background(), "second"); err != nil {
		t.Fatal(err)
	}
	if err := runtime.Send(context.Background(), "third"); err != nil {
		t.Fatal(err)
	}
	if got := stdin.lineNow(3); got != "" {
		t.Fatalf("follow-up sent while the first prompt was in flight: %s", got)
	}

	runtime.HandleLine(`{"jsonrpc":"2.0","id":3,"result":{"stopReason":"end_turn"}}`)
	assertRequest(t, stdin.line(3), 4, "session/prompt", map[string]any{
		"sessionId": "ses_1",
		"prompt":    []any{map[string]any{"type": "text", "text": "second"}},
	})
	runtime.HandleLine(`{"jsonrpc":"2.0","id":4,"result":{"stopReason":"end_turn"}}`)
	assertRequest(t, stdin.line(4), 5, "session/prompt", map[string]any{
		"sessionId": "ses_1",
		"prompt":    []any{map[string]any{"type": "text", "text": "third"}},
	})
}

func TestSendBeforeTheSessionExistsIsQueued(t *testing.T) {
	t.Parallel()

	stdin := &recordingWriteCloser{}
	runtime := NewRuntime(stdin, Config{Agent: "gemini"}, Callbacks{})

	if err := runtime.Start(); err != nil {
		t.Fatal(err)
	}
	if err := runtime.Send(context.Background(), "queued"); err != nil {
		t.Fatal(err)
	}
	runtime.HandleLine(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1}}`)
	stdin.line(1)
	runtime.HandleLine(`{"jsonrpc":"2.0","id":2,"result":{"sessionId":"ses_1"}}`)
	assertRequest(t, stdin.line(2), 3, "session/prompt", map[string]any{
		"sessionId": "ses_1",
		"prompt":    []any{map[string]any{"type": "text", "text": "queued"}},
	})
}

func TestSendAfterInputFinishesIsRejected(t *testing.T) {
	t.Parallel()

	stdin := &recordingWriteCloser{}
	runtime := NewRuntime(stdin, Config{Agent: "gemini", Prompt: "first"}, Callbacks{})
	startSession(t, runtime, stdin)
	runtime.HandleLine(`{"jsonrpc":"2.0","id":3,"result":{"stopReason":"end_turn"}}`)
	if err := runtime.FinishInput(); err != nil {
		t.Fatal(err)
	}

	if err := runtime.Send(context.Background(), "late"); err == nil {
		t.Fatal("Send succeeded after input finished")
	}
}

func TestInterruptCancelsTheActiveSession(t *testing.T) {
	t.Parallel()

	stdin := &recordingWriteCloser{}
	runtime := NewRuntime(stdin, Config{Agent: "gemini", Prompt: "first"}, Callbacks{})
	startSession(t, runtime, stdin)

	if err := runtime.Interrupt(context.Background()); err != nil {
		t.Fatal(err)
	}
	assertNotification(t, stdin.line(3), "session/cancel", map[string]any{"sessionId": "ses_1"})
}

func TestInterruptBeforeTheSessionExistsIsSentOnce(t *testing.T) {
	t.Parallel()

	stdin := &recordingWriteCloser{}
	runtime := NewRuntime(stdin, Config{Agent: "gemini", Prompt: "first"}, Callbacks{})
	if err := runtime.Start(); err != nil {
		t.Fatal(err)
	}
	if err := runtime.Interrupt(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := runtime.Interrupt(context.Background()); err != nil {
		t.Fatal(err)
	}

	runtime.HandleLine(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1}}`)
	stdin.line(1)
	runtime.HandleLine(`{"jsonrpc":"2.0","id":2,"result":{"sessionId":"ses_1"}}`)
	assertNotification(t, stdin.line(2), "session/cancel", map[string]any{"sessionId": "ses_1"})
	if got := stdin.lineNow(4); got != "" {
		t.Fatalf("unexpected extra write: %s", got)
	}
}

func TestCancelledStopReasonStopsTheTurn(t *testing.T) {
	t.Parallel()

	stdin := &recordingWriteCloser{}
	completions := make(chan Completion, 1)
	runtime := NewRuntime(stdin, Config{Agent: "gemini", Prompt: "first"}, Callbacks{
		Complete: func(completion Completion) { completions <- completion },
	})
	startSession(t, runtime, stdin)

	if err := runtime.FinishInput(); err != nil {
		t.Fatal(err)
	}
	runtime.HandleLine(`{"jsonrpc":"2.0","id":3,"result":{"stopReason":"cancelled"}}`)
	if completion := <-completions; completion.Status != "stopped" {
		t.Fatalf("completion = %#v, want stopped", completion)
	}
}

func TestStopSettlesOpenActivitiesAsStopped(t *testing.T) {
	t.Parallel()

	stdin := &recordingWriteCloser{}
	activities := make(chan Activity, 8)
	completions := make(chan Completion, 1)
	runtime := NewRuntime(stdin, Config{Agent: "gemini", Prompt: "first"}, Callbacks{
		Activity: func(event Activity) { activities <- event },
		Complete: func(completion Completion) { completions <- completion },
	})
	startSession(t, runtime, stdin)
	runtime.HandleLine(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"ses_1","update":{"sessionUpdate":"tool_call","toolCallId":"call_1","title":"bash","kind":"execute","status":"in_progress"}}}`)
	<-activities

	if err := runtime.Stop(); err != nil {
		t.Fatal(err)
	}
	assertNotification(t, stdin.line(3), "session/cancel", map[string]any{"sessionId": "ses_1"})
	settled := <-activities
	if settled.ID != "call_1" || settled.Status != "stopped" {
		t.Fatalf("settled activity = %#v, want call_1 stopped", settled)
	}
	if completion := <-completions; completion.Status != "stopped" {
		t.Fatalf("completion = %#v, want stopped", completion)
	}
	if !stdin.closed() {
		t.Fatal("stdin remains open after Stop")
	}
}

func TestPromptFailureFailsTheRun(t *testing.T) {
	t.Parallel()

	stdin := &recordingWriteCloser{}
	failures := make(chan error, 1)
	completions := make(chan Completion, 1)
	runtime := NewRuntime(stdin, Config{Agent: "opencode", Prompt: "first"}, Callbacks{
		Complete: func(completion Completion) { completions <- completion },
		Error:    func(err error) { failures <- err },
	})
	startSession(t, runtime, stdin)

	runtime.HandleLine(`{"jsonrpc":"2.0","id":3,"error":{"code":-32000,"message":"model overloaded"}}`)
	if err := <-failures; !strings.Contains(err.Error(), "model overloaded") {
		t.Fatalf("error = %v, want model overloaded", err)
	}
	if completion := <-completions; completion.Status != "failed" {
		t.Fatalf("completion = %#v, want failed", completion)
	}
}

func TestUnsupportedAgentRequestIsDeclined(t *testing.T) {
	t.Parallel()

	stdin := &recordingWriteCloser{}
	failures := make(chan error, 1)
	runtime := NewRuntime(stdin, Config{Agent: "gemini", Prompt: "first"}, Callbacks{
		Error: func(err error) { failures <- err },
	})
	startSession(t, runtime, stdin)

	runtime.HandleLine(`{"jsonrpc":"2.0","id":77,"method":"fs/read_text_file","params":{"sessionId":"ses_1","path":"/repo/go.mod"}}`)
	var got map[string]any
	if err := json.Unmarshal([]byte(stdin.line(3)), &got); err != nil {
		t.Fatalf("decode decline: %v", err)
	}
	if got["id"] != float64(77) {
		t.Fatalf("decline id = %v, want 77", got["id"])
	}
	if _, ok := got["error"]; !ok {
		t.Fatalf("decline = %#v, want a JSON-RPC error", got)
	}
	select {
	case err := <-failures:
		t.Fatalf("declining an optional client method failed the run: %v", err)
	default:
	}
}

func TestMalformedLineFailsTheRun(t *testing.T) {
	t.Parallel()

	stdin := &recordingWriteCloser{}
	failures := make(chan error, 1)
	runtime := NewRuntime(stdin, Config{Agent: "gemini"}, Callbacks{
		Error: func(err error) { failures <- err },
	})

	runtime.HandleLine(`not json`)
	if err := <-failures; !strings.Contains(err.Error(), "gemini") {
		t.Fatalf("error = %v, want the agent named", err)
	}
}

// startSession drives the handshake up to an in-flight initial prompt.
func startSession(t *testing.T, runtime *Runtime, stdin *recordingWriteCloser) {
	t.Helper()
	if err := runtime.Start(); err != nil {
		t.Fatal(err)
	}
	runtime.HandleLine(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1}}`)
	stdin.line(1)
	runtime.HandleLine(`{"jsonrpc":"2.0","id":2,"result":{"sessionId":"ses_1"}}`)
	if runtime.config.Prompt != "" {
		stdin.line(2)
	}
}

func assertRequest(t *testing.T, line string, id int, method string, params map[string]any) {
	t.Helper()
	var got map[string]any
	if err := json.Unmarshal([]byte(line), &got); err != nil {
		t.Fatalf("decode %q: %v", line, err)
	}
	want := map[string]any{"jsonrpc": "2.0", "id": float64(id), "method": method, "params": params}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("request = %#v, want %#v", got, want)
	}
}

func assertNotification(t *testing.T, line, method string, params map[string]any) {
	t.Helper()
	var got map[string]any
	if err := json.Unmarshal([]byte(line), &got); err != nil {
		t.Fatalf("decode %q: %v", line, err)
	}
	want := map[string]any{"jsonrpc": "2.0", "method": method, "params": params}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("notification = %#v, want %#v", got, want)
	}
}

type recordingWriteCloser struct {
	mu       sync.Mutex
	buffer   bytes.Buffer
	isClosed bool
}

func (w *recordingWriteCloser) Write(data []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.isClosed {
		return 0, io.ErrClosedPipe
	}
	return w.buffer.Write(data)
}

func (w *recordingWriteCloser) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.isClosed = true
	return nil
}

func (w *recordingWriteCloser) line(index int) string {
	deadline := time.Now().Add(2 * time.Second)
	for {
		if line := w.lineNow(index); line != "" {
			return line
		}
		if w.closed() || time.Now().After(deadline) {
			return ""
		}
		time.Sleep(time.Millisecond)
	}
}

func (w *recordingWriteCloser) lineNow(index int) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	lines := bytes.Split(bytes.TrimSpace(w.buffer.Bytes()), []byte{'\n'})
	if index >= len(lines) {
		return ""
	}
	return string(lines[index])
}

func (w *recordingWriteCloser) closed() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.isClosed
}
