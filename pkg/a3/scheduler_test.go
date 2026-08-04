// Test overview:
//
// System under test: Client enqueue scheduling and queued Process behavior.
// These tests protect FIFO admission, limits, cancellation, input, state, and
// asynchronous startup failure semantics.

package a3

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"
)

func TestEnqueueReturnsQueuedProcessAndRunsFIFO(t *testing.T) {
	t.Parallel()
	fake := newFakeRunner()
	client, cleanup := NewClient(
		withProcessRunner(fake),
		WithStateDir(t.TempDir()),
		WithMaxConcurrent(1),
	)
	defer cleanup()

	first, err := client.Enqueue(context.Background(), Request{Provider: ProviderClaude, Prompt: "first"})
	if err != nil {
		t.Fatal(err)
	}
	firstSubprocess := fake.waitForProcess(t)

	queuedAt := time.Now()
	second, err := client.Enqueue(context.Background(), Request{Provider: ProviderClaude, Prompt: "second"})
	if err != nil {
		t.Fatal(err)
	}
	if time.Since(queuedAt) > 100*time.Millisecond {
		t.Fatal("Enqueue blocked while the process waited for a client slot")
	}
	if first.ID() == "" || second.ID() == "" || first.ID() == second.ID() {
		t.Fatalf("process IDs = %q, %q; want distinct durable IDs", first.ID(), second.ID())
	}
	select {
	case subprocess := <-fake.started:
		t.Fatalf("queued process started before the active process finished: %#v", subprocess)
	case <-time.After(25 * time.Millisecond):
	}

	firstSubprocess.stdout.WriteString("first response\n")
	firstSubprocess.finish(nil)
	secondSubprocess := fake.waitForProcess(t)
	if got := poolPromptArg(secondSubprocess.spec); got != "second" {
		t.Fatalf("second prompt = %q, want second", got)
	}
	secondSubprocess.stdout.WriteString("second response\n")
	secondSubprocess.finish(nil)

	if _, err := first.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
	result, err := second.Wait(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if result.ID != second.ID() || !strings.Contains(result.Output, "second response") {
		t.Fatalf("second result = %#v", result)
	}
}

func TestQueuedProcessStreamReplaysAfterStart(t *testing.T) {
	t.Parallel()
	fake := newFakeRunner()
	client, cleanup := NewClient(withProcessRunner(fake), WithStateDir(t.TempDir()), WithMaxConcurrent(1))
	defer cleanup()

	active, err := client.Enqueue(context.Background(), Request{Provider: ProviderTestEcho})
	if err != nil {
		t.Fatal(err)
	}
	activeSubprocess := fake.waitForProcess(t)
	queued, err := client.Enqueue(context.Background(), Request{Provider: ProviderTestEcho})
	if err != nil {
		t.Fatal(err)
	}
	stream := queued.Stream(context.Background())

	activeSubprocess.finish(nil)
	if _, err := active.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
	queuedSubprocess := fake.waitForProcess(t)
	queuedSubprocess.stdout.WriteString("hello\n")
	queuedSubprocess.finish(nil)

	event, ok := <-stream
	if !ok {
		t.Fatal("queued stream closed without replaying text")
	}
	text, ok := event.(TextEvent)
	if !ok || text.Delta != "hello\n" {
		t.Fatalf("stream event = %#v, want hello text", event)
	}
	if _, err := queued.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestQueuedProcessStopAndContextCancellationNeverStart(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		stop func(*Process, context.CancelFunc) error
	}{
		{name: "stop", stop: func(process *Process, _ context.CancelFunc) error { return process.Stop(context.Background(), false) }},
		{name: "context", stop: func(_ *Process, cancel context.CancelFunc) error { cancel(); return nil }},
	} {
		t.Run(test.name, func(t *testing.T) {
			fake := newFakeRunner()
			client, cleanup := NewClient(withProcessRunner(fake), WithStateDir(t.TempDir()), WithMaxConcurrent(1))
			defer cleanup()

			active, err := client.Enqueue(context.Background(), Request{Provider: ProviderTestEcho})
			if err != nil {
				t.Fatal(err)
			}
			activeSubprocess := fake.waitForProcess(t)
			ctx, cancel := context.WithCancel(context.Background())
			queued, err := client.Enqueue(ctx, Request{Provider: ProviderTestEcho})
			if err != nil {
				t.Fatal(err)
			}
			if err := test.stop(queued, cancel); err != nil {
				t.Fatal(err)
			}
			_, err = queued.Wait(context.Background())
			if !errors.Is(err, ErrStopped) {
				t.Fatalf("queued Wait error = %v, want ErrStopped", err)
			}

			activeSubprocess.finish(nil)
			if _, err := active.Wait(context.Background()); err != nil {
				t.Fatal(err)
			}
			select {
			case subprocess := <-fake.started:
				t.Fatalf("stopped queued process started: %#v", subprocess)
			case <-time.After(25 * time.Millisecond):
			}
		})
	}
}

func TestOwnerContextCancellationKillsRunningProcess(t *testing.T) {
	t.Parallel()
	fake := newFakeRunner()
	client, cleanup := NewClient(withProcessRunner(fake), WithStateDir(t.TempDir()))
	defer cleanup()
	ctx, cancel := context.WithCancel(context.Background())
	process, err := client.Enqueue(ctx, Request{Provider: ProviderTestEcho})
	if err != nil {
		t.Fatal(err)
	}
	subprocess := fake.waitForProcess(t)
	go func() {
		<-subprocess.killCh
		subprocess.finish(errors.New("killed"))
	}()

	cancel()
	if _, err := process.Wait(context.Background()); !errors.Is(err, ErrStopped) {
		t.Fatalf("Wait error = %v, want ErrStopped", err)
	}
}

func TestQueuedInputWaitsForStartAndCloseIsRemembered(t *testing.T) {
	t.Parallel()
	fake := newFakeRunner()
	client, cleanup := NewClient(withProcessRunner(fake), WithStateDir(t.TempDir()), WithMaxConcurrent(1))
	defer cleanup()

	active, err := client.Enqueue(context.Background(), Request{Provider: ProviderTestEcho})
	if err != nil {
		t.Fatal(err)
	}
	activeSubprocess := fake.waitForProcess(t)
	queued, err := client.Enqueue(context.Background(), Request{Provider: ProviderTestEcho})
	if err != nil {
		t.Fatal(err)
	}

	written := make(chan error, 1)
	go func() {
		_, err := io.WriteString(queued.Input(), "queued input")
		written <- err
	}()
	select {
	case err := <-written:
		t.Fatalf("queued input returned before process start: %v", err)
	case <-time.After(25 * time.Millisecond):
	}

	activeSubprocess.finish(nil)
	if _, err := active.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
	queuedSubprocess := fake.waitForProcess(t)
	if err := <-written; err != nil {
		t.Fatal(err)
	}
	if err := queued.Input().Close(); err != nil {
		t.Fatal(err)
	}
	if got := queuedSubprocess.stdin.String(); got != "queued input\n" {
		t.Fatalf("stdin = %q, want queued input", got)
	}
	if !queuedSubprocess.stdin.Closed() {
		t.Fatal("stdin remains open after queued Input.Close")
	}
	queuedSubprocess.finish(nil)
	if _, err := queued.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestQueuedPiCloseSendsInitialPromptBeforeFinishingInput(t *testing.T) {
	t.Parallel()
	fake := newFakeRunner()
	client, cleanup := NewClient(withProcessRunner(fake), WithStateDir(t.TempDir()), WithMaxConcurrent(1))
	defer cleanup()

	active, err := client.Enqueue(context.Background(), Request{Provider: ProviderTestEcho})
	if err != nil {
		t.Fatal(err)
	}
	activeSubprocess := fake.waitForProcess(t)
	queued, err := client.Enqueue(context.Background(), Request{Provider: ProviderPi, Prompt: "hello from queue"})
	if err != nil {
		t.Fatal(err)
	}
	if err := queued.Input().Close(); err != nil {
		t.Fatal(err)
	}

	activeSubprocess.finish(nil)
	if _, err := active.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
	pi := fake.waitForProcess(t)
	commands := waitForRPCCommands(t, pi.stdin, 1)
	if commands[0]["type"] != "prompt" || commands[0]["message"] != "hello from queue" {
		t.Fatalf("first Pi command = %#v, want queued initial prompt", commands[0])
	}
	promptID, _ := commands[0]["id"].(string)
	pi.stdout.WriteString(`{"id":"` + promptID + `","type":"response","command":"prompt","success":true}` + "\n")
	pi.stdout.WriteString(`{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"done"}]}}` + "\n")
	pi.stdout.WriteString(`{"type":"agent_settled"}` + "\n")
	commands = waitForRPCCommands(t, pi.stdin, 2)
	stateID, _ := commands[1]["id"].(string)
	pi.stdout.WriteString(`{"id":"` + stateID + `","type":"response","command":"get_state","success":true,"data":{"sessionId":"queued-pi"}}` + "\n")
	waitForClosedStdin(t, pi.stdin)
	pi.finish(nil)
	result, err := queued.Wait(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if result.Message != "done" {
		t.Fatalf("Message = %q, want done", result.Message)
	}
}

func TestEnqueueStartFailureIsSettledAsynchronouslyAndReleasesSlot(t *testing.T) {
	t.Parallel()
	fake := newFakeRunner()
	fake.failNext = 1
	client, cleanup := NewClient(withProcessRunner(fake), WithStateDir(t.TempDir()), WithMaxConcurrent(1))
	defer cleanup()

	failed, err := client.Enqueue(context.Background(), Request{Provider: ProviderTestEcho})
	if err != nil {
		t.Fatalf("Enqueue returned runner failure synchronously: %v", err)
	}
	next, err := client.Enqueue(context.Background(), Request{Provider: ProviderTestEcho})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := failed.Wait(context.Background()); err == nil || !strings.Contains(err.Error(), "fake start failure") {
		t.Fatalf("failed Wait error = %v", err)
	}
	subprocess := fake.waitForProcess(t)
	subprocess.finish(nil)
	if _, err := next.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestEnqueuePreservesConversationAndPersistsRequestName(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	fake := newFakeRunner()
	client, cleanup := NewClient(withProcessRunner(fake), WithStateDir(stateDir))
	defer cleanup()
	conversation := EncodeConversation(map[string]string{"testecho": "session-1"})
	process, err := client.Enqueue(context.Background(), Request{
		Name:           "ci-review",
		Provider:       ProviderTestEcho,
		ConversationID: conversation,
	})
	if err != nil {
		t.Fatal(err)
	}
	subprocess := fake.waitForProcess(t)
	<-process.ready

	deadline := time.Now().Add(time.Second)
	for {
		states, err := ListProcesses(stateDir)
		if err != nil {
			t.Fatal(err)
		}
		if len(states) == 1 {
			if states[0].ID != process.ID() || states[0].Name != "ci-review" || states[0].Conversation != conversation {
				t.Fatalf("process state = %#v", states[0])
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for named process state")
		}
		time.Sleep(time.Millisecond)
	}

	subprocess.finish(nil)
	result, err := process.Wait(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if result.Conversation != conversation {
		t.Fatalf("Conversation = %q, want %q", result.Conversation, conversation)
	}
}

func TestEnqueueRejectsWhenClientQueueIsFull(t *testing.T) {
	t.Parallel()
	fake := newFakeRunner()
	client, cleanup := NewClient(withProcessRunner(fake), WithStateDir(t.TempDir()), WithMaxConcurrent(1))
	defer cleanup()

	active, err := client.Enqueue(context.Background(), Request{Provider: ProviderTestEcho})
	if err != nil {
		t.Fatal(err)
	}
	activeSubprocess := fake.waitForProcess(t)
	ctx, cancel := context.WithCancel(context.Background())
	queued := make([]*Process, 0, clientMaxQueueSize)
	for i := 0; i < clientMaxQueueSize; i++ {
		process, err := client.Enqueue(ctx, Request{Provider: ProviderTestEcho, Prompt: fmt.Sprint(i)})
		if err != nil {
			t.Fatalf("enqueue %d: %v", i, err)
		}
		queued = append(queued, process)
	}
	if _, err := client.Enqueue(context.Background(), Request{Provider: ProviderTestEcho}); !errors.Is(err, ErrQueueFull) {
		t.Fatalf("overflow error = %v, want ErrQueueFull", err)
	}
	cancel()
	for i, process := range queued {
		if _, err := process.Wait(context.Background()); !errors.Is(err, ErrStopped) {
			t.Fatalf("queued process %d error = %v, want ErrStopped", i, err)
		}
	}
	activeSubprocess.finish(nil)
	if _, err := active.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestEnqueueRejectsInvalidCodexSandboxBeforeAdmission(t *testing.T) {
	t.Parallel()
	fake := newFakeRunner()
	client, cleanup := NewClient(withProcessRunner(fake), WithStateDir(t.TempDir()))
	defer cleanup()

	process, err := client.Enqueue(context.Background(), Request{
		Provider: ProviderCodex,
		Sandbox:  Sandbox("host-filesystem"),
	})
	if err == nil || !strings.Contains(err.Error(), `unsupported codex sandbox "host-filesystem"`) {
		t.Fatalf("Enqueue process = %#v, error = %v", process, err)
	}
	if got := fake.processCount(); got != 0 {
		t.Fatalf("started processes = %d, want 0", got)
	}
}

func poolPromptArg(spec CommandSpec) string {
	for i := 0; i < len(spec.Args)-1; i++ {
		if spec.Args[i] == "-p" {
			return spec.Args[i+1]
		}
	}
	return ""
}
