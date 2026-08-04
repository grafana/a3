// Test overview:
//
// System under test: the Codex app-server-backed process runtime exposed through pkg/a3.
// These tests exercise live event projection, conversation capture, interruption, raw output, and terminal outcomes.
// The suite protects the public process contract while the Codex protocol remains internal.

package a3

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestCodexAppServerStreamsAndSettles(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := NewClient(withProcessRunner(fake), WithStateDir(t.TempDir()))
	defer cleanup()
	process, err := client.Enqueue(context.Background(), Request{Provider: ProviderCodex, Prompt: "hello", Workdir: "/workspace"})
	if err != nil {
		t.Fatal(err)
	}
	subprocess := fake.waitForProcess(t)
	if got := strings.Join(subprocess.spec.Args, " "); got != "app-server --stdio" {
		t.Fatalf("command args = %q", got)
	}

	waitForRPCCommands(t, subprocess.stdin, 1)
	subprocess.stdout.WriteString(`{"id":1,"result":{}}` + "\n")
	commands := waitForRPCCommands(t, subprocess.stdin, 3)
	if commands[1]["method"] != "initialized" || commands[2]["method"] != "thread/start" {
		t.Fatalf("handshake commands = %#v", commands)
	}
	subprocess.stdout.WriteString(`{"id":2,"result":{"thread":{"id":"thread-1"}}}` + "\n")
	commands = waitForRPCCommands(t, subprocess.stdin, 4)
	if commands[3]["method"] != "turn/start" {
		t.Fatalf("turn command = %#v", commands[3])
	}
	subprocess.stdout.WriteString(`{"id":3,"result":{"turn":{"id":"turn-1"}}}` + "\n")
	subprocess.stdout.WriteString(`{"method":"item/agentMessage/delta","params":{"itemId":"message-1","delta":"hi 👋"}}` + "\n")
	subprocess.stdout.WriteString(`{"method":"item/started","params":{"item":{"id":"command-1","type":"commandExecution","command":"go test","cwd":"/workspace","status":"inProgress"}}}` + "\n")
	subprocess.stdout.WriteString(`{"method":"item/completed","params":{"item":{"id":"command-1","type":"commandExecution","command":"go test","cwd":"/workspace","status":"completed"}}}` + "\n")
	subprocess.stdout.WriteString(`{"method":"turn/completed","params":{"threadId":"thread-1","turn":{"id":"turn-1","status":"completed","items":[]}}}` + "\n")
	subprocess.waitForSignal(t, syscall.SIGTERM)
	subprocess.finish(errors.New("signal: terminated"))

	result, err := process.Wait(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if result.Message != "hi 👋" {
		t.Fatalf("Message = %q", result.Message)
	}
	if !strings.Contains(result.Output, `"method":"item/agentMessage/delta"`) {
		t.Fatalf("raw Output did not retain app-server JSONL: %q", result.Output)
	}
	threadID, err := result.Conversation.Get(ProviderCodex)
	if err != nil || threadID != "thread-1" {
		t.Fatalf("Conversation = %q, %v", threadID, err)
	}

	var events []StreamEvent
	var lifecycle []ProcessEvent
	for event := range process.Stream(context.Background()) {
		if processEvent, ok := event.(ProcessEvent); ok {
			lifecycle = append(lifecycle, processEvent)
			continue
		}
		events = append(events, event)
	}
	if len(lifecycle) != 3 {
		t.Fatalf("process lifecycle = %#v, want queued, running, completed", lifecycle)
	}
	if got := []ProcessState{lifecycle[0].State, lifecycle[1].State, lifecycle[2].State}; !reflect.DeepEqual(got, []ProcessState{ProcessStateQueued, ProcessStateRunning, ProcessStateCompleted}) {
		t.Fatalf("process lifecycle = %#v", lifecycle)
	}
	if terminal := lifecycle[2]; terminal.ExitCode != -1 {
		t.Fatalf("terminal process event = %#v, want successful managed exit -1", terminal)
	}
	if len(events) != 3 {
		t.Fatalf("stream events = %#v", events)
	}
	text, ok := events[0].(TextEvent)
	if !ok || text.Delta != "hi 👋" {
		t.Fatalf("text event = %#v", events[0])
	}
	started, ok := events[1].(ActivityEvent)
	if !ok || started.ID != "codex:command-1" || started.Status != ActivityStatusRunning || started.TextOffset != 4 {
		t.Fatalf("started activity = %#v", events[1])
	}
	completed, ok := events[2].(ActivityEvent)
	if !ok || completed.ID != started.ID || completed.Status != ActivityStatusCompleted {
		t.Fatalf("completed activity = %#v", events[2])
	}
}

func TestClientAskKeepsCodexAppServerInputOpenThroughTurn(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := NewClient(withProcessRunner(fake), WithStateDir(t.TempDir()))
	defer cleanup()
	type askResult struct {
		result Result
		err    error
	}
	done := make(chan askResult, 1)
	go func() {
		result, err := client.Ask(context.Background(), Request{Provider: ProviderCodex, Prompt: "hello"})
		done <- askResult{result: result, err: err}
	}()

	subprocess := fake.waitForProcess(t)
	waitForRPCCommands(t, subprocess.stdin, 1)
	if subprocess.stdin.Closed() {
		t.Fatal("Ask closed Codex app-server stdin after initialize")
	}
	subprocess.stdout.WriteString(`{"id":1,"result":{}}` + "\n")
	waitForRPCCommands(t, subprocess.stdin, 3)
	subprocess.stdout.WriteString(`{"id":2,"result":{"thread":{"id":"thread-ask"}}}` + "\n")
	waitForRPCCommands(t, subprocess.stdin, 4)
	subprocess.stdout.WriteString(`{"id":3,"result":{"turn":{"id":"turn-ask"}}}` + "\n")
	subprocess.stdout.WriteString(`{"method":"item/agentMessage/delta","params":{"itemId":"message-1","delta":"done"}}` + "\n")
	subprocess.stdout.WriteString(`{"method":"turn/completed","params":{"threadId":"thread-ask","turn":{"id":"turn-ask","status":"completed","items":[]}}}` + "\n")
	subprocess.waitForSignal(t, syscall.SIGTERM)
	subprocess.finish(errors.New("signal: terminated"))

	got := <-done
	if got.err != nil {
		t.Fatal(got.err)
	}
	if got.result.Message != "done" {
		t.Fatalf("Message = %q, want done", got.result.Message)
	}
}

func TestCodexShutdownInterruptsTurnAndStopsActivities(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := NewClient(withProcessRunner(fake), WithStateDir(t.TempDir()))
	defer cleanup()
	process, err := client.Enqueue(context.Background(), Request{Provider: ProviderCodex, Prompt: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	subprocess := fake.waitForProcess(t)
	waitForRPCCommands(t, subprocess.stdin, 1)
	subprocess.stdout.WriteString(`{"id":1,"result":{}}` + "\n")
	waitForRPCCommands(t, subprocess.stdin, 3)
	subprocess.stdout.WriteString(`{"id":2,"result":{"thread":{"id":"thread-1"}}}` + "\n")
	waitForRPCCommands(t, subprocess.stdin, 4)
	subprocess.stdout.WriteString(`{"id":3,"result":{"turn":{"id":"turn-1"}}}` + "\n")
	subprocess.stdout.WriteString(`{"method":"item/started","params":{"item":{"id":"command-1","type":"commandExecution","command":"sleep 10","cwd":"/workspace","status":"inProgress"}}}` + "\n")
	waitForActiveActivity(t, process, "codex:command-1")

	done := make(chan error, 1)
	go func() { done <- process.Stop(context.Background(), false) }()
	commands := waitForRPCCommands(t, subprocess.stdin, 5)
	if commands[4]["method"] != "turn/interrupt" {
		t.Fatalf("cancellation command = %#v", commands[4])
	}
	subprocess.waitForSignal(t, syscall.SIGTERM)
	subprocess.finish(errors.New("signal: terminated"))
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("Shutdown did not return")
	}
	_, err = process.Wait(context.Background())
	if !errors.Is(err, ErrStopped) {
		t.Fatalf("Wait error = %v, want ErrStopped", err)
	}
	var terminal ActivityEvent
	for raw := range process.Stream(context.Background()) {
		if event, ok := raw.(ActivityEvent); ok {
			terminal = event
		}
	}
	if terminal.ID != "codex:command-1" || terminal.Status != ActivityStatusStopped {
		t.Fatalf("terminal activity = %#v", terminal)
	}
}

func TestCodexShutdownSignalsProcessWhenInterruptWriteFails(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := NewClient(withProcessRunner(fake), WithStateDir(t.TempDir()))
	defer cleanup()
	process, err := client.Enqueue(context.Background(), Request{Provider: ProviderCodex, Prompt: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	subprocess := fake.waitForProcess(t)
	waitForRPCCommands(t, subprocess.stdin, 1)
	subprocess.stdout.WriteString(`{"id":1,"result":{}}` + "\n")
	waitForRPCCommands(t, subprocess.stdin, 3)
	subprocess.stdout.WriteString(`{"id":2,"result":{"thread":{"id":"thread-1"}}}` + "\n")
	waitForRPCCommands(t, subprocess.stdin, 4)
	subprocess.stdout.WriteString(`{"id":3,"result":{"turn":{"id":"turn-1"}}}` + "\n")
	subprocess.stdout.WriteString(`{"method":"item/started","params":{"item":{"id":"command-1","type":"commandExecution","command":"go test","status":"inProgress"}}}` + "\n")
	waitForActiveActivity(t, process, "codex:command-1")

	subprocess.stdin.mu.Lock()
	subprocess.stdin.writeErr = errors.New("stdin unavailable")
	subprocess.stdin.mu.Unlock()
	done := make(chan error, 1)
	go func() { done <- process.Stop(context.Background(), false) }()
	subprocess.waitForSignal(t, syscall.SIGTERM)
	subprocess.finish(errors.New("signal: terminated"))
	if err := <-done; err == nil || !strings.Contains(err.Error(), "stdin unavailable") {
		t.Fatalf("Shutdown error = %v, want interrupt write error", err)
	}
}

func waitForActiveActivity(t *testing.T, process *Process, id string) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		process.streamMu.Lock()
		_, ok := process.streamActive[id]
		process.streamMu.Unlock()
		if ok {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("timed out waiting for active activity %q", id)
}
