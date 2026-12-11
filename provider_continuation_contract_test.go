// Test overview:
//
// System under test: provider-neutral early continuation discovery across every
// managed provider transport. These tests prove that native IDs are published
// before completion, retained for replay without duplicates, and preserved in
// the final Result while allowing later native records to refresh that Result.

package a3

import (
	"context"
	"errors"
	"syscall"
	"testing"
	"time"
)

func TestJSONProvidersPublishNativeContinuationBeforeCompletion(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		provider   Provider
		firstLine  string
		finalLine  string
		wantEvent  Continuation
		wantResult Continuation
	}{
		{
			name:       "claude",
			provider:   Claude,
			firstLine:  `{"type":"stream_event","session_id":"claude-session","event":{"type":"message_start"}}`,
			finalLine:  `{"type":"result","session_id":"claude-final","is_error":false}`,
			wantEvent:  "claude-session",
			wantResult: "claude-final",
		},
		{
			name:       "grafana-assistant",
			provider:   GrafanaAssistant,
			firstLine:  `{"type":"status","taskId":"task-1","contextId":"assistant-context","state":"working"}`,
			finalLine:  `{"type":"status","taskId":"task-1","contextId":"assistant-final","state":"completed","final":true}`,
			wantEvent:  "assistant-context",
			wantResult: "assistant-final",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			fake := newFakeRunner()
			client, cleanup := newTestClient(withProcessRunner(fake))
			defer cleanup()
			conversation, err := client.Start(context.Background(), Request{Provider: test.provider})
			if err != nil {
				t.Fatal(err)
			}
			early := conversation.Stream(context.Background())
			process := fake.waitForProcess(t)

			process.stdout.WriteString(test.firstLine + "\n")
			if got := waitForContinuation(t, early); got != test.wantEvent {
				t.Fatalf("early continuation = %q, want %q", got, test.wantEvent)
			}

			// Repeating the discovery record must not publish a second event. A
			// later native ID still refreshes the value returned from Wait.
			process.stdout.WriteString(test.firstLine + "\n")
			process.stdout.WriteString(test.finalLine + "\n")
			process.finish(nil)
			result, err := conversation.Wait(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			assertContinuationSettlement(t, conversation, early, result, test.wantEvent, test.wantResult)
		})
	}
}

func TestCodexPublishesThreadContinuationBeforeCompletion(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()
	conversation, err := client.Start(context.Background(), Request{Provider: Codex, Prompt: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	early := conversation.Stream(context.Background())
	process := fake.waitForProcess(t)

	waitForRPCCommands(t, process.stdin, 1)
	process.stdout.WriteString(`{"id":1,"result":{}}` + "\n")
	waitForRPCCommands(t, process.stdin, 3)
	process.stdout.WriteString(`{"id":2,"result":{"thread":{"id":"codex-thread"}}}` + "\n")
	waitForRPCCommands(t, process.stdin, 4)
	process.stdout.WriteString(`{"method":"thread/started","params":{"thread":{"id":"codex-thread"}}}` + "\n")
	if got := waitForContinuation(t, early); got != "codex-thread" {
		t.Fatalf("early continuation = %q, want codex-thread", got)
	}

	process.stdout.WriteString(`{"id":3,"result":{"turn":{"id":"turn-1"}}}` + "\n")
	process.stdout.WriteString(`{"method":"turn/completed","params":{"threadId":"codex-thread","turn":{"id":"turn-1","status":"completed","items":[]}}}` + "\n")
	process.waitForSignal(t, syscall.SIGTERM)
	process.finish(errors.New("signal: terminated"))
	result, err := conversation.Wait(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	assertContinuationSettlement(t, conversation, early, result, "codex-thread", "codex-thread")
}

func TestACPProvidersPublishSessionContinuationBeforeCompletion(t *testing.T) {
	t.Parallel()

	for _, provider := range []Provider{Gemini, Cursor, Qwen, Opencode} {
		t.Run(string(provider), func(t *testing.T) {
			t.Parallel()

			fake := newFakeRunner()
			client, cleanup := newTestClient(withProcessRunner(fake))
			defer cleanup()
			conversation, err := client.Start(context.Background(), Request{Provider: provider, Prompt: "hello"})
			if err != nil {
				t.Fatal(err)
			}
			early := conversation.Stream(context.Background())
			process := fake.waitForProcess(t)

			waitForRPCCommands(t, process.stdin, 1)
			process.stdout.WriteString(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1}}` + "\n")
			waitForRPCCommands(t, process.stdin, 2)
			process.stdout.WriteString(`{"jsonrpc":"2.0","id":2,"result":{"sessionId":"acp-session"}}` + "\n")
			if got := waitForContinuation(t, early); got != "acp-session" {
				t.Fatalf("early continuation = %q, want acp-session", got)
			}

			waitForRPCCommands(t, process.stdin, 3)
			process.stdout.WriteString(`{"jsonrpc":"2.0","id":3,"result":{"stopReason":"end_turn"}}` + "\n")
			result, err := waitForACPExit(t, process, conversation)
			if err != nil {
				t.Fatal(err)
			}
			assertContinuationSettlement(t, conversation, early, result, "acp-session", "acp-session")
		})
	}
}

func TestPiPublishesSessionContinuationBeforeCompletion(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()
	conversation, err := client.Start(context.Background(), Request{Provider: Pi, Prompt: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	early := conversation.Stream(context.Background())
	process := fake.waitForProcess(t)

	commands := waitForRPCCommands(t, process.stdin, 1)
	promptID, _ := commands[0]["id"].(string)
	process.stdout.WriteString(`{"id":"` + promptID + `","type":"response","command":"prompt","success":true}` + "\n")
	if err := conversation.Input().Close(); err != nil {
		t.Fatal(err)
	}
	process.stdout.WriteString(`{"type":"agent_settled"}` + "\n")
	commands = waitForRPCCommands(t, process.stdin, 2)
	stateID, _ := commands[1]["id"].(string)
	process.stdout.WriteString(`{"id":"` + stateID + `","type":"response","command":"get_state","success":true,"data":{"sessionId":"pi-session"}}` + "\n")
	if got := waitForContinuation(t, early); got != "pi-session" {
		t.Fatalf("early continuation = %q, want pi-session", got)
	}

	waitForClosedStdin(t, process.stdin)
	process.finish(nil)
	result, err := conversation.Wait(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	assertContinuationSettlement(t, conversation, early, result, "pi-session", "pi-session")
}

func TestSuppliedContinuationPublishesPromptlyAndReplaysOnce(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()
	conversation, err := client.Start(context.Background(), Request{
		Provider:     TestEcho,
		Continuation: Continuation("supplied-session"),
	})
	if err != nil {
		t.Fatal(err)
	}
	early := conversation.Stream(context.Background())
	process := fake.waitForProcess(t)
	if got := waitForContinuation(t, early); got != "supplied-session" {
		t.Fatalf("early continuation = %q, want supplied-session", got)
	}

	conversation.captureContinuation("supplied-session")
	conversation.captureContinuation("supplied-session")
	process.finish(nil)
	result, err := conversation.Wait(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	assertContinuationSettlement(t, conversation, early, result, "supplied-session", "supplied-session")
}

func waitForContinuation(t *testing.T, stream <-chan StreamEvent) Continuation {
	t.Helper()
	timer := time.NewTimer(time.Second)
	defer timer.Stop()
	for {
		select {
		case raw, ok := <-stream:
			if !ok {
				t.Fatal("stream closed before continuation event")
			}
			if event, ok := raw.(ContinuationEvent); ok {
				return event.Continuation
			}
		case <-timer.C:
			t.Fatal("timed out waiting for continuation event")
		}
	}
}

func assertContinuationSettlement(
	t *testing.T,
	conversation *Conversation,
	early <-chan StreamEvent,
	result Result,
	wantEvent Continuation,
	wantResult Continuation,
) {
	t.Helper()
	for raw := range early {
		if event, ok := raw.(ContinuationEvent); ok {
			t.Fatalf("duplicate early continuation event = %q", event.Continuation)
		}
	}
	if result.Continuation != wantResult {
		t.Fatalf("Result.Continuation = %q, want %q", result.Continuation, wantResult)
	}

	var replay []Continuation
	for raw := range conversation.Stream(context.Background()) {
		if event, ok := raw.(ContinuationEvent); ok {
			replay = append(replay, event.Continuation)
		}
	}
	if len(replay) != 1 || replay[0] != wantEvent {
		t.Fatalf("replayed continuations = %q, want exactly [%q]", replay, wantEvent)
	}
}
