// Test overview:
//
// System under test: handler-only process output retention.
// These tests exercise long raw event streams with result and replay capture
// disabled. The suite protects incremental protocol consumers from retained
// output growth while ensuring lifecycle handlers still receive every event.

package a3

import (
	"context"
	"sync"
	"testing"
)

func TestHandlerOnlyClientDoesNotRetainLongStream(t *testing.T) {
	const eventCount = 10_000
	fake := newFakeRunner()
	handler := &countingProcessHandler{}
	client, cleanup := NewClient(
		WithProcessRunner(fake),
		WithStateDir(t.TempDir()),
		WithHandler(handler),
		WithOutputRetention(false),
	)
	t.Cleanup(func() {
		if err := cleanup(); err != nil {
			t.Error(err)
		}
	})

	process, err := client.StartCommand(context.Background(), Request{Provider: ProviderCodex}, CommandSpec{Path: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	for range eventCount {
		fake.last.stdout.WriteString("{\"method\":\"item/agentMessage/delta\",\"params\":{\"itemId\":\"answer\",\"delta\":\"x\"}}\n")
	}
	fake.last.finish(nil)
	result, err := process.Wait(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if result.Output != "" || result.Stderr != "" || result.Message != "" {
		t.Fatalf("handler-only result retained output: %#v", result)
	}
	if got := handler.stdoutCount(); got != eventCount {
		t.Fatalf("stdout handler events = %d, want %d", got, eventCount)
	}

	process.mu.Lock()
	rawBytes := process.stdout.Len() + process.stderr.Len()
	process.mu.Unlock()
	process.streamMu.Lock()
	streamEvents := len(process.streamEvents)
	streamBytes := len(process.streamText)
	process.streamMu.Unlock()
	if rawBytes != 0 || streamEvents != 0 || streamBytes != 0 {
		t.Fatalf("retained raw=%d stream_events=%d stream_bytes=%d", rawBytes, streamEvents, streamBytes)
	}
}

type countingProcessHandler struct {
	mu     sync.Mutex
	stdout int
}

func (h *countingProcessHandler) Started(ctx context.Context, _ ProcessInfo) context.Context {
	return ctx
}

func (h *countingProcessHandler) Event(_ context.Context, event Event) {
	if event.Type != EventStdout {
		return
	}
	h.mu.Lock()
	h.stdout++
	h.mu.Unlock()
}

func (*countingProcessHandler) Finished(context.Context, Result) {}

func (h *countingProcessHandler) stdoutCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.stdout
}
