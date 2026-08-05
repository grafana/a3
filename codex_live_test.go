// Test overview:
//
// System under test: the Codex app-server-backed process runtime exposed through package a3.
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
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()
	process, err := client.Start(context.Background(), Request{Provider: Codex, Prompt: "hello", Workdir: "/workspace"})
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
	if result.Continuation != "thread-1" {
		t.Fatalf("Continuation = %q, want thread-1", result.Continuation)
	}

	var events []StreamEvent
	var lifecycle []ConversationEvent
	var continuations []ContinuationEvent
	for event := range process.Stream(context.Background()) {
		if processEvent, ok := event.(ConversationEvent); ok {
			lifecycle = append(lifecycle, processEvent)
			continue
		}
		if continuation, ok := event.(ContinuationEvent); ok {
			continuations = append(continuations, continuation)
			continue
		}
		events = append(events, event)
	}
	if len(continuations) != 1 || continuations[0].Continuation != "thread-1" {
		t.Fatalf("continuation events = %#v, want thread-1 once", continuations)
	}
	if len(lifecycle) != 2 {
		t.Fatalf("process lifecycle = %#v, want running, completed", lifecycle)
	}
	if got := []ConversationState{lifecycle[0].State, lifecycle[1].State}; !reflect.DeepEqual(got, []ConversationState{ConversationStateRunning, ConversationStateCompleted}) {
		t.Fatalf("process lifecycle = %#v", lifecycle)
	}
	if terminal := lifecycle[1]; terminal.ExitCode != -1 {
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

func TestCodexAppServerProjectsChildThreadsEndToEnd(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()
	conversation, err := client.Start(context.Background(), Request{Provider: Codex, Prompt: "delegate"})
	if err != nil {
		t.Fatal(err)
	}
	subprocess := fake.waitForProcess(t)
	waitForRPCCommands(t, subprocess.stdin, 1)
	subprocess.stdout.WriteString(`{"id":1,"result":{}}` + "\n")
	waitForRPCCommands(t, subprocess.stdin, 3)
	subprocess.stdout.WriteString(`{"id":2,"result":{"thread":{"id":"root-thread"}}}` + "\n")
	waitForRPCCommands(t, subprocess.stdin, 4)
	subprocess.stdout.WriteString(`{"id":3,"result":{"turn":{"id":"root-turn"}}}` + "\n")

	subprocess.stdout.WriteString(`{"method":"item/started","params":{"threadId":"root-thread","turnId":"root-turn","item":{"id":"spawn-1","type":"collabAgentToolCall","tool":"spawnAgent","senderThreadId":"root-thread","receiverThreadIds":["child-thread"],"agentsStates":{"child-thread":{"status":"running"}},"status":"inProgress"}}}` + "\n")
	subprocess.stdout.WriteString(`{"method":"item/agentMessage/delta","params":{"threadId":"child-thread","turnId":"child-turn","itemId":"child-message","delta":"child answer"}}` + "\n")
	subprocess.stdout.WriteString(`{"method":"item/started","params":{"threadId":"child-thread","turnId":"child-turn","item":{"id":"child-command","type":"commandExecution","command":"go test ./...","cwd":"/workspace","status":"inProgress"}}}` + "\n")
	subprocess.stdout.WriteString(`{"method":"turn/completed","params":{"threadId":"child-thread","turn":{"id":"child-turn","status":"completed","items":[]}}}` + "\n")
	subprocess.stdout.WriteString(`{"method":"turn/completed","params":{"threadId":"root-thread","turn":{"id":"root-turn","status":"completed","items":[]}}}` + "\n")
	subprocess.waitForSignal(t, syscall.SIGTERM)
	subprocess.finish(errors.New("signal: terminated"))

	if _, err := conversation.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
	var threads []ThreadEvent
	var childText TextEvent
	var childActivity ActivityEvent
	for raw := range conversation.Stream(context.Background()) {
		switch event := raw.(type) {
		case ThreadEvent:
			threads = append(threads, event)
		case TextEvent:
			if event.ThreadID != "" && event.Delta != "\n" {
				childText = event
			}
		case ActivityEvent:
			if event.ThreadID != "" {
				childActivity = event
			}
		}
	}
	wantThreads := []ThreadEvent{
		{ID: "child-thread", Status: ThreadStatusRunning},
		{ID: "child-thread", Status: ThreadStatusCompleted},
	}
	if !reflect.DeepEqual(threads, wantThreads) {
		t.Fatalf("threads = %#v, want %#v", threads, wantThreads)
	}
	if childText.ThreadID != "child-thread" || childText.Delta != "child answer" {
		t.Fatalf("child text = %#v", childText)
	}
	if childActivity.ThreadID != "child-thread" || childActivity.ID != "codex:child-command" {
		t.Fatalf("child activity = %#v", childActivity)
	}
}

func TestClientAskKeepsCodexAppServerInputOpenThroughTurn(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()
	type askResult struct {
		result Result
		err    error
	}
	done := make(chan askResult, 1)
	go func() {
		result, err := client.Ask(context.Background(), Request{Provider: Codex, Prompt: "hello"})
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
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()
	process, err := client.Start(context.Background(), Request{Provider: Codex, Prompt: "hello"})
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
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()
	process, err := client.Start(context.Background(), Request{Provider: Codex, Prompt: "hello"})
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

func waitForActiveActivity(t *testing.T, process *Conversation, id string) {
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
