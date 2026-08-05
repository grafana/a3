// Test overview:
//
// System under test: provider-neutral streaming and stop behavior for a3 processes.
// These tests exercise plain stdout fallback, provider JSON deltas, per-message terminal deduplication, late stream subscribers, result message assembly, and process stopping.
// The suite protects the streaming API contract from provider-specific output changes.

package a3

import (
	"context"
	"errors"
	"reflect"
	"syscall"
	"testing"
	"time"
)

func TestProcessStreamFallsBackToPlainStdout(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()

	process, err := client.Start(context.Background(), Request{Provider: TestEcho})
	if err != nil {
		t.Fatal(err)
	}
	subprocess := fake.waitForProcess(t)

	stream := process.Stream(context.Background())
	subprocess.stdout.WriteString("hello\nworld\n")
	subprocess.finish(nil)

	events := collectStream(t, stream)
	want := []TextEvent{
		{ID: "stdout", Text: "hello\n", Delta: "hello\n"},
		{ID: "stdout", Text: "hello\nworld\n", Delta: "world\n"},
	}
	if !reflect.DeepEqual(events, want) {
		t.Fatalf("events = %#v, want %#v", events, want)
	}

	result, err := process.Wait(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if result.Message != "hello\nworld\n" {
		t.Fatalf("Message = %q", result.Message)
	}
	if result.Output != "hello\nworld\n" {
		t.Fatalf("Output = %q", result.Output)
	}
}

func TestProcessStreamParsesClaudeDeltasWithoutDuplicatingFinalMessage(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()

	process, err := client.Start(context.Background(), Request{Provider: Claude})
	if err != nil {
		t.Fatal(err)
	}
	subprocess := fake.waitForProcess(t)
	commands := waitForRPCCommands(t, subprocess.stdin, 1)
	initializeID, _ := commands[0]["request_id"].(string)
	subprocess.stdout.WriteString(`{"type":"control_response","response":{"subtype":"success","request_id":"` + initializeID + `","response":{}}}` + "\n")
	waitForRPCCommands(t, subprocess.stdin, 2)

	stream := process.Stream(context.Background())
	subprocess.stdout.WriteString(`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"hel"}}}` + "\n")
	subprocess.stdout.WriteString(`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"lo"}}}` + "\n")
	subprocess.stdout.WriteString(`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"hello"}]}}` + "\n")
	subprocess.stdout.WriteString(`{"type":"result","subtype":"success","session_id":"claude-session","is_error":false,"result":"hello"}` + "\n")
	subprocess.finish(nil)

	events := collectStream(t, stream)
	want := []TextEvent{
		{ID: "agent", Text: "hel", Delta: "hel"},
		{ID: "agent", Text: "hello", Delta: "lo"},
	}
	if !reflect.DeepEqual(events, want) {
		t.Fatalf("events = %#v, want %#v", events, want)
	}

	result, err := process.Wait(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if result.Message != "hello" {
		t.Fatalf("Message = %q", result.Message)
	}
}

func TestProcessStreamDeduplicatesTerminalTextPerMessage(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		provider Provider
		lines    []string
	}{
		{
			name:     "claude",
			provider: Claude,
			lines: []string{
				`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"first"}}}`,
				`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"first"}]}}`,
				`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"sec"}}}`,
				`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"second"}]}}`,
				`{"type":"result","subtype":"success","result":"second"}`,
			},
		},
		{
			name:     "qwen",
			provider: Qwen,
			lines: []string{
				`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"first"}}}`,
				`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"first"}]}}`,
				`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"sec"}}}`,
				`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"second"}]}}`,
				`{"type":"result","subtype":"success","result":"second"}`,
			},
		},
		{
			name:     "pi",
			provider: Pi,
			lines: []string{
				`{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"first"}}`,
				`{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"first"}]}}`,
				`{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"sec"}}`,
				`{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"second"}]}}`,
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			process := newActivityTestProcess()
			process.req.Provider = tt.provider
			for _, line := range tt.lines {
				process.appendStreamFromEvent(Event{Type: EventStdout, Data: line})
			}
			if got := process.streamMessage(); got != "first\nsecond" {
				t.Fatalf("message = %q, want first\\nsecond", got)
			}
			var deltas []string
			for _, event := range process.streamEvents {
				if text, ok := event.(TextEvent); ok {
					deltas = append(deltas, text.Delta)
				}
			}
			wantDeltas := []string{"first", "\n", "sec", "ond"}
			if !reflect.DeepEqual(deltas, wantDeltas) {
				t.Fatalf("deltas = %#v, want %#v", deltas, wantDeltas)
			}
		})
	}
}

func TestProcessStreamEmitsSeparatorEventBetweenPiMessages(t *testing.T) {
	t.Parallel()

	process := newActivityTestProcess()
	process.req.Provider = Pi
	process.appendStreamFromEvent(Event{Type: EventStdout, Data: `{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"rpc: first"}]}}`})
	process.appendStreamFromEvent(Event{Type: EventStdout, Data: `{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"rpc: second"}]}}`})

	want := []TextEvent{
		{ID: "agent", Text: "rpc: first", Delta: "rpc: first"},
		{ID: "agent", Text: "rpc: first\n", Delta: "\n"},
		{ID: "agent", Text: "rpc: first\nrpc: second", Delta: "rpc: second"},
	}
	var got []TextEvent
	for _, event := range process.streamEvents {
		if text, ok := event.(TextEvent); ok {
			got = append(got, text)
		}
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("events = %#v, want %#v", got, want)
	}
}

func TestProcessStreamSeparatesCodexMessageItems(t *testing.T) {
	t.Parallel()

	process := newActivityTestProcess()
	process.appendStreamDelta("message-1", "first")
	process.appendStreamDelta("message-2", "second")
	if got := process.streamMessage(); got != "first\nsecond" {
		t.Fatalf("message = %q, want first\\nsecond", got)
	}
}

func TestProcessStreamReplaysEventsToLateSubscribers(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()

	process, err := client.Start(context.Background(), Request{Provider: TestEcho})
	if err != nil {
		t.Fatal(err)
	}
	subprocess := fake.waitForProcess(t)
	subprocess.stdout.WriteString("ready\n")
	subprocess.finish(nil)
	if _, err := process.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}

	events := collectStream(t, process.Stream(context.Background()))
	want := []TextEvent{{ID: "stdout", Text: "ready\n", Delta: "ready\n"}}
	if !reflect.DeepEqual(events, want) {
		t.Fatalf("events = %#v, want %#v", events, want)
	}
}

func TestClientAskReturnsResponseMessage(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()

	started := make(chan *fakeProcess, 1)
	go func() {
		p := fake.waitForProcess(t)
		started <- p
		waitForStdin(t, p.stdin, "question\n", true)
		p.stdout.WriteString("answer\n")
		p.finish(nil)
	}()

	result, err := client.Ask(context.Background(), Request{Provider: TestEcho, Prompt: "question"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Message != "answer\n" {
		t.Fatalf("Message = %q", result.Message)
	}
	subprocess := <-started
	if got := subprocess.stdin.String(); got != "question\n" {
		t.Fatalf("stdin = %q", got)
	}
	if !subprocess.stdin.Closed() {
		t.Fatal("stdin was not closed")
	}
}

func TestProcessStopSignalsOrKills(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		force     bool
		wantSig   syscall.Signal
		wantKill  bool
		finishErr error
	}{
		{name: "graceful", force: false, wantSig: syscall.SIGTERM},
		{name: "force", force: true, wantKill: true, finishErr: errors.New("killed")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			fake := newFakeRunner()
			client, cleanup := newTestClient(withProcessRunner(fake))
			defer cleanup()
			process, err := client.Start(context.Background(), Request{Provider: TestEcho})
			if err != nil {
				t.Fatal(err)
			}
			subprocess := fake.waitForProcess(t)
			<-process.ready

			done := make(chan error, 1)
			go func() {
				done <- process.Stop(context.Background(), tt.force)
			}()
			if tt.wantKill {
				select {
				case <-subprocess.killCh:
				case <-time.After(time.Second):
					t.Fatal("timed out waiting for kill")
				}
			} else {
				subprocess.waitForSignal(t, tt.wantSig)
			}
			subprocess.finish(tt.finishErr)
			if err := <-done; err != nil && tt.finishErr == nil {
				t.Fatal(err)
			}

			if tt.wantKill {
				if !subprocess.killed {
					t.Fatal("process was not killed")
				}
				return
			}
		})
	}
}

func TestProcessStopContextControlsWait(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		stop func(*Conversation) error
	}{
		{name: "graceful", stop: func(process *Conversation) error { return process.Stop(context.Background(), false) }},
		{name: "force", stop: func(process *Conversation) error { return process.Stop(context.Background(), true) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			fake := newFakeRunner()
			client, cleanup := newTestClient(withProcessRunner(fake))
			defer cleanup()
			process, err := client.Start(context.Background(), Request{Provider: TestEcho})
			if err != nil {
				t.Fatal(err)
			}
			subprocess := fake.waitForProcess(t)
			process.appendActivityAtCurrentText(ActivityEvent{ID: "tool-1", Kind: ActivityKindTool, Status: StatusRunning})
			go func() {
				select {
				case <-subprocess.sigCh:
				case <-subprocess.killCh:
				}
				subprocess.finish(errors.New("terminated"))
			}()
			if err := tt.stop(process); err != nil {
				t.Fatal(err)
			}
			_, err = process.Wait(context.Background())
			if !errors.Is(err, ErrStopped) {
				t.Fatalf("Wait error = %v, want ErrStopped", err)
			}
			events := process.Stream(context.Background())
			var terminal ActivityEvent
			for raw := range events {
				if event, ok := raw.(ActivityEvent); ok {
					terminal = event
				}
			}
			if terminal.ID != "tool-1" || terminal.Status != StatusStopped {
				t.Fatalf("terminal activity = %#v, want stopped tool-1", terminal)
			}
		})
	}
}

func TestProcessStopReturnsWhenContextIsCanceled(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()
	process, err := client.Start(context.Background(), Request{Provider: TestEcho})
	if err != nil {
		t.Fatal(err)
	}
	subprocess := fake.waitForProcess(t)
	<-process.ready

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := process.Stop(ctx, false); !errors.Is(err, context.Canceled) {
		t.Fatalf("Stop error = %v, want context.Canceled", err)
	}
	subprocess.waitForSignal(t, syscall.SIGTERM)
	subprocess.finish(errors.New("terminated"))
}

func TestProcessForceStopEscalatesAfterGracefulTimeout(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()
	process, err := client.Start(context.Background(), Request{Provider: TestEcho})
	if err != nil {
		t.Fatal(err)
	}
	subprocess := fake.waitForProcess(t)
	<-process.ready

	gracefulCtx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := process.Stop(gracefulCtx, false); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("graceful Stop error = %v, want context.DeadlineExceeded", err)
	}
	subprocess.waitForSignal(t, syscall.SIGTERM)

	forceDone := make(chan error, 1)
	go func() { forceDone <- process.Stop(context.Background(), true) }()
	select {
	case <-subprocess.killCh:
	case <-time.After(time.Second):
		subprocess.finish(errors.New("released after missing force escalation"))
		<-forceDone
		t.Fatal("force Stop did not kill after graceful timeout")
	}
	subprocess.finish(errors.New("killed"))
	if err := <-forceDone; err != nil {
		t.Fatal(err)
	}
}

func collectStream(t *testing.T, stream <-chan StreamEvent) []TextEvent {
	t.Helper()
	var events []TextEvent
	for raw := range stream {
		switch event := raw.(type) {
		case ConversationEvent, ContinuationEvent:
			continue
		case TextEvent:
			events = append(events, event)
		default:
			t.Fatalf("stream event = %T, want conversation, continuation, or text event", raw)
		}
	}
	return events
}
