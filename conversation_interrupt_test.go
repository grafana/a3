// Test overview:
//
// System under test: provider-aware process capabilities and agent interruption.
// These tests protect the public support snapshot, lifecycle propagation, native
// Codex and Pi interruption, unsupported modes, and terminal races.

package a3

import (
	"context"
	"errors"
	"reflect"
	"syscall"
	"testing"
	"time"
)

func TestProcessSupportMatchesNativeTransport(t *testing.T) {
	t.Parallel()

	tests := []struct {
		provider Provider
		want     Capabilities
	}{
		{provider: Claude, want: Capabilities{FollowUp: true, Interactions: true, PermissionInteractions: true}},
		{provider: Codex, want: Capabilities{Interrupt: true, Interactions: true, PermissionInteractions: true}},
		// The ACP providers gain session cancellation and structured prompts from
		// the Agent Client Protocol.
		{provider: Gemini, want: Capabilities{Interrupt: true, FollowUp: true, Interactions: true, PermissionInteractions: true}},
		{provider: Cursor, want: Capabilities{Interrupt: true, FollowUp: true, Interactions: true, PermissionInteractions: true}},
		{provider: Qwen, want: Capabilities{Interrupt: true, FollowUp: true, Interactions: true, PermissionInteractions: true}},
		{provider: Opencode, want: Capabilities{Interrupt: true, FollowUp: true, Interactions: true, PermissionInteractions: true}},
		{provider: Pi, want: Capabilities{Interrupt: true, FollowUp: true, Interactions: true}},
		{provider: GrafanaAssistant, want: Capabilities{}},
		{provider: TestEcho, want: Capabilities{FollowUp: true, Interactions: true, PermissionInteractions: true}},
	}
	for _, tt := range tests {
		t.Run(string(tt.provider), func(t *testing.T) {
			t.Parallel()

			fake := newFakeRunner()
			client, cleanup := newTestClient(withProcessRunner(fake))
			defer cleanup()
			process, err := client.Start(context.Background(), Request{Provider: tt.provider})
			if err != nil {
				t.Fatal(err)
			}
			if process.Capabilities != tt.want {
				t.Fatalf("Capabilities = %#v, want %#v", process.Capabilities, tt.want)
			}

			subprocess := fake.waitForProcess(t)
			<-process.ready
			subprocess.finish(nil)
			_, _ = process.Wait(context.Background())
			processEvents := 0
			for raw := range process.Stream(context.Background()) {
				event, ok := raw.(ConversationEvent)
				if !ok {
					continue
				}
				processEvents++
				if event.Capabilities != tt.want {
					t.Fatalf("%s event Capabilities = %#v, want %#v", event.State, event.Capabilities, tt.want)
				}
			}
			if processEvents != 2 {
				t.Fatalf("process events = %d, want running, terminal", processEvents)
			}
		})
	}
}

func TestProcessInputRejectsUnsupportedFollowUp(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()
	conversation, err := client.Start(context.Background(), Request{
		Provider: GrafanaAssistant,
		Prompt:   "What alerts are firing?",
	})
	if err != nil {
		t.Fatal(err)
	}
	subprocess := fake.waitForProcess(t)
	<-conversation.ready

	if _, err := conversation.Input().Write([]byte("Investigate the most urgent one")); !errors.Is(err, ErrFollowUpUnsupported) {
		t.Fatalf("Input Write error = %v, want ErrFollowUpUnsupported", err)
	}
	if got := subprocess.stdin.String(); got != "" {
		t.Fatalf("stdin = %q, want no unsupported follow-up", got)
	}
	if err := conversation.Input().Close(); err != nil {
		t.Fatalf("Input Close error = %v", err)
	}

	subprocess.finish(nil)
	if _, err := conversation.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestStartCommandDoesNotClaimAgentInterruptSupport(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()
	process, err := client.StartCommand(context.Background(), Request{Provider: Codex}, CommandSpec{Path: "custom-agent"})
	if err != nil {
		t.Fatal(err)
	}
	want := Capabilities{FollowUp: true}
	if process.Capabilities != want {
		t.Fatalf("Capabilities = %#v, want %#v", process.Capabilities, want)
	}
	if err := process.InterruptAgent(context.Background()); !errors.Is(err, ErrInterruptUnsupported) {
		t.Fatalf("InterruptAgent error = %v, want ErrInterruptUnsupported", err)
	}

	subprocess := fake.waitForProcess(t)
	if got := subprocess.stdin.String(); got != "" {
		t.Fatalf("stdin = %q, want no interrupt data", got)
	}
	select {
	case signal := <-subprocess.sigCh:
		t.Fatalf("unexpected signal %v", signal)
	default:
	}
	subprocess.finish(nil)
	if _, err := process.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestCodexInterruptAgentQueuesUntilTurnStarts(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()
	process, err := client.Start(context.Background(), Request{Provider: Codex, Prompt: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	subprocess := fake.waitForProcess(t)
	if err := process.InterruptAgent(context.Background()); err != nil {
		t.Fatal(err)
	}

	waitForRPCCommands(t, subprocess.stdin, 1)
	subprocess.stdout.WriteString(`{"id":1,"result":{}}` + "\n")
	waitForRPCCommands(t, subprocess.stdin, 3)
	subprocess.stdout.WriteString(`{"id":2,"result":{"thread":{"id":"thread-1"}}}` + "\n")
	waitForRPCCommands(t, subprocess.stdin, 4)
	subprocess.stdout.WriteString(`{"id":3,"result":{"turn":{"id":"turn-1"}}}` + "\n")
	commands := waitForRPCCommands(t, subprocess.stdin, 5)
	if got := commands[4]["method"]; got != "turn/interrupt" {
		t.Fatalf("interrupt method = %#v, want turn/interrupt", got)
	}
	if got := commands[4]["params"]; !reflect.DeepEqual(got, map[string]any{"threadId": "thread-1", "turnId": "turn-1"}) {
		t.Fatalf("interrupt params = %#v", got)
	}
	select {
	case signal := <-subprocess.sigCh:
		t.Fatalf("InterruptAgent sent OS signal %v", signal)
	default:
	}

	subprocess.stdout.WriteString(`{"method":"turn/completed","params":{"threadId":"thread-1","turn":{"id":"turn-1","status":"interrupted","items":[]}}}` + "\n")
	subprocess.waitForSignal(t, syscall.SIGTERM)
	subprocess.finish(errors.New("signal: terminated"))
	if _, err := process.Wait(context.Background()); !errors.Is(err, ErrStopped) {
		t.Fatalf("Wait error = %v, want ErrStopped", err)
	}
}

func TestPiInterruptAgentAbortsCurrentGenerationWithoutStoppingProcess(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()
	process, err := client.Start(context.Background(), Request{Provider: Pi, Prompt: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	subprocess := fake.waitForProcess(t)
	commands := waitForRPCCommands(t, subprocess.stdin, 1)
	promptID, _ := commands[0]["id"].(string)
	if err := process.InterruptAgent(context.Background()); err != nil {
		t.Fatal(err)
	}
	commands = waitForRPCCommands(t, subprocess.stdin, 2)
	if got := commands[1]["type"]; got != "abort" {
		t.Fatalf("interrupt command = %#v, want abort", commands[1])
	}
	select {
	case signal := <-subprocess.sigCh:
		t.Fatalf("InterruptAgent sent OS signal %v", signal)
	default:
	}

	subprocess.stdout.WriteString(`{"id":"` + promptID + `","type":"response","command":"prompt","success":true}` + "\n")
	subprocess.stdout.WriteString(`{"type":"message_end","message":{"role":"assistant","content":[],"stopReason":"aborted"}}` + "\n")
	if err := process.Input().Close(); err != nil {
		t.Fatal(err)
	}
	subprocess.stdout.WriteString(`{"type":"agent_settled"}` + "\n")
	commands = waitForRPCCommands(t, subprocess.stdin, 3)
	stateID, _ := commands[2]["id"].(string)
	subprocess.stdout.WriteString(`{"id":"` + stateID + `","type":"response","command":"get_state","success":true,"data":{"sessionId":"pi-session"}}` + "\n")
	waitForClosedStdin(t, subprocess.stdin)
	subprocess.finish(nil)
	if _, err := process.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestInterruptAgentAfterProcessFinishesIsIdempotent(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()
	process, err := client.Start(context.Background(), Request{Provider: Codex})
	if err != nil {
		t.Fatal(err)
	}
	subprocess := fake.waitForProcess(t)
	subprocess.finish(nil)
	_, _ = process.Wait(context.Background())
	before := subprocess.stdin.String()
	if err := process.InterruptAgent(context.Background()); err != nil {
		t.Fatalf("InterruptAgent after finish = %v, want nil", err)
	}
	if got := subprocess.stdin.String(); got != before {
		t.Fatalf("stdin changed after terminal interrupt: before %q after %q", before, got)
	}
	select {
	case signal := <-subprocess.sigCh:
		t.Fatalf("terminal interrupt sent signal %v", signal)
	case <-time.After(10 * time.Millisecond):
	}
}
