// Test overview:
//
// System under test: the Agent Client Protocol runtime exposed through package a3.
// These tests exercise transport selection, live event projection, continuation
// capture, model selection, interactions, interruption, and terminal outcomes for
// every ACP provider.
// The suite protects the public conversation contract while ACP remains internal.

package a3

import (
	"context"
	"errors"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestACPProvidersStartTheirNativeAgent(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		provider Provider
		args     string
	}{
		{provider: Gemini, args: "--acp"},
		{provider: Qwen, args: "--acp"},
		{provider: Cursor, args: "acp"},
		{provider: Opencode, args: "acp"},
	} {
		t.Run(string(test.provider), func(t *testing.T) {
			t.Parallel()

			fake := newFakeRunner()
			client, cleanup := newTestClient(withProcessRunner(fake))
			defer cleanup()
			conversation, err := client.Start(context.Background(), Request{
				Provider: test.provider, Prompt: "hello", Workdir: "/workspace",
			})
			if err != nil {
				t.Fatal(err)
			}
			subprocess := fake.waitForProcess(t)
			if got := strings.Join(subprocess.spec.Args, " "); got != test.args {
				t.Fatalf("command args = %q, want %q", got, test.args)
			}
			if !conversation.Capabilities.Interactions {
				t.Fatal("Capabilities.Interactions = false, want structured interactions")
			}
			if !conversation.Capabilities.Interrupt {
				t.Fatal("Capabilities.Interrupt = false, want session cancellation")
			}

			handshake := waitForRPCCommands(t, subprocess.stdin, 1)
			if handshake[0]["method"] != "initialize" {
				t.Fatalf("first command = %#v, want initialize", handshake[0])
			}
			subprocess.stdout.WriteString(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1}}` + "\n")
			session := waitForRPCCommands(t, subprocess.stdin, 2)
			if session[1]["method"] != "session/new" {
				t.Fatalf("second command = %#v, want session/new", session[1])
			}
			params, ok := session[1]["params"].(map[string]any)
			if !ok || params["cwd"] != "/workspace" {
				t.Fatalf("session/new params = %#v, want cwd /workspace", session[1]["params"])
			}

			subprocess.stdout.WriteString(`{"jsonrpc":"2.0","id":2,"result":{"sessionId":"ses_1"}}` + "\n")
			prompt := waitForRPCCommands(t, subprocess.stdin, 3)
			if prompt[2]["method"] != "session/prompt" {
				t.Fatalf("third command = %#v, want session/prompt", prompt[2])
			}
			subprocess.stdout.WriteString(`{"jsonrpc":"2.0","id":3,"result":{"stopReason":"end_turn"}}` + "\n")

			result, err := waitForACPExit(t, subprocess, conversation)
			if err != nil {
				t.Fatal(err)
			}
			if result.Continuation != "ses_1" {
				t.Fatalf("Continuation = %q, want ses_1", result.Continuation)
			}
		})
	}
}

func TestACPStreamsTextActivitiesAndContinuation(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()
	conversation, err := client.Start(context.Background(), Request{Provider: Gemini, Prompt: "hello", Workdir: "/workspace"})
	if err != nil {
		t.Fatal(err)
	}
	subprocess := fake.waitForProcess(t)
	startACPSession(t, subprocess)

	subprocess.stdout.WriteString(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"ses_1","update":{"sessionUpdate":"agent_message_chunk","messageId":"msg_1","content":{"type":"text","text":"hi 👋"}}}}` + "\n")
	subprocess.stdout.WriteString(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"ses_1","update":{"sessionUpdate":"tool_call","toolCallId":"call_1","title":"go test","kind":"execute","status":"in_progress"}}}` + "\n")
	subprocess.stdout.WriteString(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"ses_1","update":{"sessionUpdate":"tool_call_update","toolCallId":"call_1","status":"completed"}}}` + "\n")
	subprocess.stdout.WriteString(`{"jsonrpc":"2.0","id":3,"result":{"stopReason":"end_turn"}}` + "\n")

	result, err := waitForACPExit(t, subprocess, conversation)
	if err != nil {
		t.Fatal(err)
	}
	if result.Message != "hi 👋" {
		t.Fatalf("Message = %q, want hi 👋", result.Message)
	}
	if !strings.Contains(result.Output, `"method":"session/update"`) {
		t.Fatalf("raw Output did not retain ACP JSONL: %q", result.Output)
	}

	var (
		text          []TextEvent
		activities    []ActivityEvent
		continuations []ContinuationEvent
	)
	for event := range conversation.Stream(context.Background()) {
		switch event := event.(type) {
		case TextEvent:
			text = append(text, event)
		case ActivityEvent:
			activities = append(activities, event)
		case ContinuationEvent:
			continuations = append(continuations, event)
		}
	}
	if len(text) != 1 || text[0].Delta != "hi 👋" {
		t.Fatalf("text events = %#v", text)
	}
	if len(continuations) != 1 || continuations[0].Continuation != "ses_1" {
		t.Fatalf("continuation events = %#v, want ses_1 once", continuations)
	}
	if len(activities) != 2 {
		t.Fatalf("activity events = %#v, want start and completion", activities)
	}
	if activities[0].ID != "gemini:call_1" || activities[0].Kind != ActivityKindCommand || activities[0].Status != StatusRunning {
		t.Fatalf("started activity = %#v", activities[0])
	}
	if activities[0].TextOffset != 4 {
		t.Fatalf("started activity TextOffset = %d, want 4", activities[0].TextOffset)
	}
	// tool_call_update omits kind, so the projected activity keeps the opening kind.
	if activities[1].ID != "gemini:call_1" || activities[1].Kind != ActivityKindCommand || activities[1].Status != StatusCompleted {
		t.Fatalf("completed activity = %#v", activities[1])
	}
}

func TestACPPermissionBecomesAStreamInteraction(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()
	conversation, err := client.Start(context.Background(), Request{Provider: Opencode, Prompt: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	subprocess := fake.waitForProcess(t)
	stream := conversation.Stream(context.Background())
	startACPSession(t, subprocess)

	subprocess.stdout.WriteString(`{"jsonrpc":"2.0","id":0,"method":"session/request_permission","params":{"sessionId":"ses_1","toolCall":{"toolCallId":"call_1","title":"echo hello","kind":"execute"},"options":[{"optionId":"once","kind":"allow_once","name":"Allow once"},{"optionId":"reject","kind":"reject_once","name":"Reject"}]}}` + "\n")

	var interaction InteractionEvent
	for event := range stream {
		if candidate, ok := event.(InteractionEvent); ok && candidate.Status == StatusRunning {
			interaction = candidate
			break
		}
	}
	if interaction.ID != "call_1" || interaction.Kind != "permission" {
		t.Fatalf("interaction = %#v, want call_1 permission", interaction)
	}
	if interaction.Title != "Approve command" || interaction.Prompt != "echo hello" {
		t.Fatalf("title = %q prompt = %q", interaction.Title, interaction.Prompt)
	}
	if len(interaction.Choices) != 2 || interaction.Choices[0].ID != "once" {
		t.Fatalf("choices = %#v", interaction.Choices)
	}
	if interaction.AllowText {
		t.Fatal("AllowText = true, want a choice-only ACP prompt")
	}

	if err := conversation.InteractionReply(context.Background(), interaction.ID, InteractionResponse{ChoiceIDs: []string{"once"}}); err != nil {
		t.Fatal(err)
	}
	commands := waitForRPCCommands(t, subprocess.stdin, 4)
	outcome, ok := commands[3]["result"].(map[string]any)
	if !ok {
		t.Fatalf("permission reply = %#v, want a JSON-RPC result", commands[3])
	}
	selected, ok := outcome["outcome"].(map[string]any)
	if !ok || selected["outcome"] != "selected" || selected["optionId"] != "once" {
		t.Fatalf("outcome = %#v, want the selected option", outcome)
	}

	subprocess.stdout.WriteString(`{"jsonrpc":"2.0","id":3,"result":{"stopReason":"end_turn"}}` + "\n")
	if _, err := waitForACPExit(t, subprocess, conversation); err != nil {
		t.Fatal(err)
	}
}

func TestACPUnattendedInteractionIsCancelledBeforeWaiting(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()
	conversation, err := client.Start(context.Background(), Request{Provider: Qwen, Prompt: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	subprocess := fake.waitForProcess(t)
	startACPSession(t, subprocess)

	waitDone := make(chan error, 1)
	go func() {
		_, err := conversation.Wait(context.Background())
		waitDone <- err
	}()
	waitForInteractionWaitOwnership(t, conversation)

	// No handler and no public stream own prompts, so a3 declines rather than
	// hanging or approving.
	subprocess.stdout.WriteString(`{"jsonrpc":"2.0","id":0,"method":"session/request_permission","params":{"sessionId":"ses_1","toolCall":{"toolCallId":"call_1","title":"rm -rf /","kind":"execute"},"options":[{"optionId":"allow","kind":"allow_once","name":"Allow"}]}}` + "\n")
	commands := waitForRPCCommands(t, subprocess.stdin, 4)
	outcome, _ := commands[3]["result"].(map[string]any)
	cancelled, _ := outcome["outcome"].(map[string]any)
	if cancelled["outcome"] != "cancelled" {
		t.Fatalf("unattended outcome = %#v, want cancelled", outcome)
	}

	subprocess.stdout.WriteString(`{"jsonrpc":"2.0","id":3,"result":{"stopReason":"end_turn"}}` + "\n")
	subprocess.waitForSignal(t, syscall.SIGTERM)
	subprocess.finish(errors.New("signal: terminated"))
	if err := <-waitDone; err != nil {
		t.Fatal(err)
	}
}

func TestACPModelIsAppliedThroughTheProtocol(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()
	conversation, err := client.Start(context.Background(), Request{
		Provider: Opencode, Prompt: "hello", Model: "anthropic/claude-haiku-4-5",
	})
	if err != nil {
		t.Fatal(err)
	}
	subprocess := fake.waitForProcess(t)
	if got := strings.Join(subprocess.spec.Args, " "); got != "acp" {
		t.Fatalf("command args = %q, want acp without a model flag", got)
	}

	subprocess.stdout.WriteString(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1}}` + "\n")
	subprocess.stdout.WriteString(`{"jsonrpc":"2.0","id":2,"result":{"sessionId":"ses_1","configOptions":[{"type":"select","id":"model","name":"Model","category":"model","currentValue":"default","options":[{"name":"Claude Haiku","value":"anthropic/claude-haiku-4-5"}]}]}}` + "\n")
	commands := waitForRPCCommands(t, subprocess.stdin, 3)
	if commands[2]["method"] != "session/set_config_option" {
		t.Fatalf("third command = %#v, want session/set_config_option", commands[2])
	}
	params, _ := commands[2]["params"].(map[string]any)
	if params["configId"] != "model" || params["value"] != "anthropic/claude-haiku-4-5" {
		t.Fatalf("set_config_option params = %#v", params)
	}

	subprocess.stdout.WriteString(`{"jsonrpc":"2.0","id":3,"result":null}` + "\n")
	prompt := waitForRPCCommands(t, subprocess.stdin, 4)
	if prompt[3]["method"] != "session/prompt" {
		t.Fatalf("fourth command = %#v, want session/prompt", prompt[3])
	}
	subprocess.stdout.WriteString(`{"jsonrpc":"2.0","id":4,"result":{"stopReason":"end_turn"}}` + "\n")
	if _, err := waitForACPExit(t, subprocess, conversation); err != nil {
		t.Fatal(err)
	}
}

func TestACPResumesSessionsThroughSessionLoad(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()
	conversation, err := client.Start(context.Background(), Request{
		Provider: Cursor, Prompt: "again", Continuation: "chat-7", Workdir: "/workspace",
	})
	if err != nil {
		t.Fatal(err)
	}
	subprocess := fake.waitForProcess(t)
	subprocess.stdout.WriteString(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1,"agentCapabilities":{"loadSession":true}}}` + "\n")
	commands := waitForRPCCommands(t, subprocess.stdin, 2)
	if commands[1]["method"] != "session/load" {
		t.Fatalf("second command = %#v, want session/load", commands[1])
	}
	params, _ := commands[1]["params"].(map[string]any)
	if params["sessionId"] != "chat-7" {
		t.Fatalf("session/load params = %#v", params)
	}

	// A replayed history record arrives before session/load returns and must not
	// restate old content.
	subprocess.stdout.WriteString(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"chat-7","update":{"sessionUpdate":"agent_message_chunk","messageId":"msg_0","content":{"type":"text","text":"old"}}}}` + "\n")
	subprocess.stdout.WriteString(`{"jsonrpc":"2.0","id":2,"result":null}` + "\n")
	waitForRPCCommands(t, subprocess.stdin, 3)
	subprocess.stdout.WriteString(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"chat-7","update":{"sessionUpdate":"agent_message_chunk","messageId":"msg_1","content":{"type":"text","text":"new"}}}}` + "\n")
	subprocess.stdout.WriteString(`{"jsonrpc":"2.0","id":3,"result":{"stopReason":"end_turn"}}` + "\n")

	result, err := waitForACPExit(t, subprocess, conversation)
	if err != nil {
		t.Fatal(err)
	}
	if result.Continuation != "chat-7" {
		t.Fatalf("Continuation = %q, want chat-7", result.Continuation)
	}
	if result.Message != "new" {
		t.Fatalf("Message = %q, want only post-replay content", result.Message)
	}
}

func TestACPInterruptAgentCancelsTheSession(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()
	conversation, err := client.Start(context.Background(), Request{Provider: Gemini, Prompt: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	subprocess := fake.waitForProcess(t)
	startACPSession(t, subprocess)

	if err := conversation.InterruptAgent(context.Background()); err != nil {
		t.Fatal(err)
	}
	commands := waitForRPCCommands(t, subprocess.stdin, 4)
	if commands[3]["method"] != "session/cancel" {
		t.Fatalf("interrupt command = %#v, want session/cancel", commands[3])
	}

	subprocess.stdout.WriteString(`{"jsonrpc":"2.0","id":3,"result":{"stopReason":"cancelled"}}` + "\n")
	subprocess.waitForSignal(t, syscall.SIGTERM)
	subprocess.finish(errors.New("signal: terminated"))
	if _, err := conversation.Wait(context.Background()); !errors.Is(err, ErrStopped) {
		t.Fatalf("Wait error = %v, want ErrStopped", err)
	}
}

func TestACPFollowUpInputSendsAnotherPrompt(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()
	conversation, err := client.Start(context.Background(), Request{Provider: Gemini, Prompt: "first"})
	if err != nil {
		t.Fatal(err)
	}
	subprocess := fake.waitForProcess(t)
	input := conversation.Input()
	startACPSession(t, subprocess)

	if _, err := input.Write([]byte("second")); err != nil {
		t.Fatal(err)
	}
	// ACP accepts one prompt turn at a time, so the follow-up waits its turn.
	subprocess.stdout.WriteString(`{"jsonrpc":"2.0","id":3,"result":{"stopReason":"end_turn"}}` + "\n")
	commands := waitForRPCCommands(t, subprocess.stdin, 4)
	params, _ := commands[3]["params"].(map[string]any)
	blocks, _ := params["prompt"].([]any)
	if len(blocks) != 1 {
		t.Fatalf("follow-up prompt = %#v", params)
	}
	block, _ := blocks[0].(map[string]any)
	if block["text"] != "second" {
		t.Fatalf("follow-up text = %#v, want second", block)
	}

	if err := input.Close(); err != nil {
		t.Fatal(err)
	}
	subprocess.stdout.WriteString(`{"jsonrpc":"2.0","id":4,"result":{"stopReason":"end_turn"}}` + "\n")
	subprocess.waitForSignal(t, syscall.SIGTERM)
	subprocess.finish(errors.New("signal: terminated"))
	if _, err := conversation.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestACPShutdownToleratesAnAgentThatAlreadyExited(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()
	conversation, err := client.Start(context.Background(), Request{Provider: Opencode, Prompt: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	subprocess := fake.waitForProcess(t)
	// Most ACP agents exit as soon as a3 closes their input, so the shutdown
	// signal that follows can arrive after the process is gone.
	subprocess.signalErr = os.ErrProcessDone
	startACPSession(t, subprocess)
	subprocess.stdout.WriteString(`{"jsonrpc":"2.0","id":3,"result":{"stopReason":"end_turn"}}` + "\n")

	if _, err := waitForACPExit(t, subprocess, conversation); err != nil {
		t.Fatalf("Wait error = %v, want a clean settlement", err)
	}
}

func TestACPExpectedShutdownReportsSuccessfulExit(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()
	conversation, err := client.Start(context.Background(), Request{Provider: Cursor, Prompt: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	subprocess := fake.waitForProcess(t)
	startACPSession(t, subprocess)
	subprocess.stdout.WriteString(`{"jsonrpc":"2.0","id":3,"result":{"stopReason":"end_turn"}}` + "\n")

	result, err := waitForACPExit(t, subprocess, conversation)
	if err != nil {
		t.Fatalf("Wait error = %v, want a clean expected shutdown", err)
	}
	if result.ExitCode != -1 {
		t.Fatalf("ExitCode = %d, want the provider's raw exit code -1", result.ExitCode)
	}
	if !result.ExitOK {
		t.Fatal("ExitOK = false, want an expected provider shutdown")
	}
}

func TestACPProtocolFailureIsReported(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()
	conversation, err := client.Start(context.Background(), Request{Provider: Gemini, Prompt: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	subprocess := fake.waitForProcess(t)
	waitForRPCCommands(t, subprocess.stdin, 1)
	subprocess.stdout.WriteString(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1}}` + "\n")
	waitForRPCCommands(t, subprocess.stdin, 2)
	subprocess.stdout.WriteString(`{"jsonrpc":"2.0","id":2,"error":{"code":-32000,"message":"Gemini API key is missing"}}` + "\n")
	subprocess.waitForSignal(t, syscall.SIGTERM)
	subprocess.finish(errors.New("signal: terminated"))

	if _, err := conversation.Wait(context.Background()); err == nil || !strings.Contains(err.Error(), "Gemini API key is missing") {
		t.Fatalf("Wait error = %v, want the ACP session failure", err)
	}
}

func TestACPUnexpectedExitBeforeCompletionFailsTheRun(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()
	conversation, err := client.Start(context.Background(), Request{Provider: Cursor, Prompt: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	subprocess := fake.waitForProcess(t)
	startACPSession(t, subprocess)
	subprocess.finish(nil)

	result, err := conversation.Wait(context.Background())
	if err == nil || !strings.Contains(err.Error(), "EOF") {
		t.Fatalf("Wait error = %v, want an unexpected EOF failure", err)
	}
	if result.ExitOK {
		t.Fatal("ExitOK = true after an unexpected ACP exit")
	}
}

// startACPSession drives the handshake up to an in-flight initial prompt.
func startACPSession(t *testing.T, subprocess *fakeProcess) {
	t.Helper()
	waitForRPCCommands(t, subprocess.stdin, 1)
	subprocess.stdout.WriteString(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1}}` + "\n")
	waitForRPCCommands(t, subprocess.stdin, 2)
	subprocess.stdout.WriteString(`{"jsonrpc":"2.0","id":2,"result":{"sessionId":"ses_1"}}` + "\n")
	waitForRPCCommands(t, subprocess.stdin, 3)
}

// waitForACPExit waits the way callers do. An ACP agent stays available after a
// turn settles, so Wait closes provider input first and a3 then asks the agent
// process to exit.
func waitForACPExit(t *testing.T, subprocess *fakeProcess, conversation *Conversation) (Result, error) {
	t.Helper()
	type outcome struct {
		result Result
		err    error
	}
	done := make(chan outcome, 1)
	go func() {
		result, err := conversation.Wait(context.Background())
		done <- outcome{result: result, err: err}
	}()
	subprocess.waitForSignal(t, syscall.SIGTERM)
	subprocess.finish(errors.New("signal: terminated"))
	got := <-done
	return got.result, got.err
}

func waitForInteractionWaitOwnership(t *testing.T, conversation *Conversation) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		conversation.interactionMu.Lock()
		owned := conversation.waitOwnsInteractions
		conversation.interactionMu.Unlock()
		if owned {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("timed out waiting for Wait to own interactions")
}
