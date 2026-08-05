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
		want     ProcessSupport
	}{
		{provider: ProviderClaude, want: ProcessSupport{Input: true}},
		{provider: ProviderCodex, want: ProcessSupport{Interrupt: true}},
		{provider: ProviderGemini, want: ProcessSupport{Input: true}},
		{provider: ProviderCursor, want: ProcessSupport{Input: true}},
		{provider: ProviderQwen, want: ProcessSupport{Input: true}},
		{provider: ProviderOpencode, want: ProcessSupport{Input: true}},
		{provider: ProviderPi, want: ProcessSupport{Interrupt: true, Input: true}},
		{provider: ProviderTestEcho, want: ProcessSupport{Input: true}},
	}
	for _, tt := range tests {
		t.Run(string(tt.provider), func(t *testing.T) {
			t.Parallel()

			fake := newFakeRunner()
			client, cleanup := NewClient(withProcessRunner(fake), WithStateDir(t.TempDir()))
			defer cleanup()
			process, err := client.Enqueue(context.Background(), Request{Provider: tt.provider})
			if err != nil {
				t.Fatal(err)
			}
			if process.Supports != tt.want {
				t.Fatalf("Supports = %#v, want %#v", process.Supports, tt.want)
			}

			subprocess := fake.waitForProcess(t)
			<-process.ready
			subprocess.finish(nil)
			_, _ = process.Wait(context.Background())
			processEvents := 0
			for raw := range process.Stream(context.Background()) {
				event, ok := raw.(ProcessEvent)
				if !ok {
					continue
				}
				processEvents++
				if event.Supports != tt.want {
					t.Fatalf("%s event Supports = %#v, want %#v", event.State, event.Supports, tt.want)
				}
			}
			if processEvents != 3 {
				t.Fatalf("process events = %d, want queued, running, terminal", processEvents)
			}
		})
	}
}

func TestEnqueueCommandDoesNotClaimAgentInterruptSupport(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := NewClient(withProcessRunner(fake), WithStateDir(t.TempDir()))
	defer cleanup()
	process, err := client.EnqueueCommand(context.Background(), Request{Provider: ProviderCodex}, CommandSpec{Path: "custom-agent"})
	if err != nil {
		t.Fatal(err)
	}
	want := ProcessSupport{Input: true}
	if process.Supports != want {
		t.Fatalf("Supports = %#v, want %#v", process.Supports, want)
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

func TestInterruptAgentRejectsQueuedProcess(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := NewClient(withProcessRunner(fake), WithStateDir(t.TempDir()), WithMaxConcurrent(1))
	defer cleanup()
	active, err := client.Enqueue(context.Background(), Request{Provider: ProviderTestEcho})
	if err != nil {
		t.Fatal(err)
	}
	activeSubprocess := fake.waitForProcess(t)
	queued, err := client.Enqueue(context.Background(), Request{Provider: ProviderCodex})
	if err != nil {
		t.Fatal(err)
	}
	if !queued.Supports.Interrupt {
		t.Fatal("queued Codex process does not advertise interrupt support")
	}
	if err := queued.InterruptAgent(context.Background()); !errors.Is(err, ErrInterruptUnavailable) {
		t.Fatalf("InterruptAgent error = %v, want ErrInterruptUnavailable", err)
	}
	if err := queued.Stop(context.Background(), false); err != nil {
		t.Fatal(err)
	}

	activeSubprocess.finish(nil)
	if _, err := active.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestCodexInterruptAgentQueuesUntilTurnStarts(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := NewClient(withProcessRunner(fake), WithStateDir(t.TempDir()))
	defer cleanup()
	process, err := client.Enqueue(context.Background(), Request{Provider: ProviderCodex, Prompt: "hello"})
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
	client, cleanup := NewClient(withProcessRunner(fake), WithStateDir(t.TempDir()))
	defer cleanup()
	process, err := client.Enqueue(context.Background(), Request{Provider: ProviderPi, Prompt: "hello"})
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
	client, cleanup := NewClient(withProcessRunner(fake), WithStateDir(t.TempDir()))
	defer cleanup()
	process, err := client.Enqueue(context.Background(), Request{Provider: ProviderCodex})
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
