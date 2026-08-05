// Test overview:
//
// System under test: provider-native continuation discovery in Stream.
// These tests protect prompt emission for resumed sessions, discovery timing,
// replay, de-duplication, and final Result continuation state.

package a3

import (
	"context"
	"testing"
)

func TestStreamReplaysSuppliedContinuationExactlyOnce(t *testing.T) {
	t.Parallel()

	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer cleanup()
	process, err := client.Start(context.Background(), Request{
		Provider:     TestEcho,
		Continuation: Continuation("native-session"),
	})
	if err != nil {
		t.Fatal(err)
	}
	subprocess := fake.waitForProcess(t)
	subprocess.finish(nil)
	result, err := process.Wait(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	var got []ContinuationEvent
	for event := range process.Stream(context.Background()) {
		if event, ok := event.(ContinuationEvent); ok {
			got = append(got, event)
		}
	}
	if len(got) != 1 || got[0].Continuation != "native-session" {
		t.Fatalf("continuation events = %#v, want one native-session", got)
	}
	if result.Continuation != "native-session" {
		t.Fatalf("Result.Continuation = %q, want native-session", result.Continuation)
	}
}

func TestProviderContinuationDiscoveryEmitsOnceAndKeepsFinalValue(t *testing.T) {
	t.Parallel()

	process := newActivityTestProcess()
	process.req.Provider = Gemini
	process.appendStreamFromEvent(Event{Type: EventStdout, Data: `{"type":"init","session_id":"session-1"}`})
	process.appendStreamFromEvent(Event{Type: EventStdout, Data: `{"type":"message","session_id":"session-1","role":"assistant","content":"hello","delta":true}`})
	process.appendStreamFromEvent(Event{Type: EventStdout, Data: `{"type":"result","session_id":"session-final","status":"success"}`})

	var got []ContinuationEvent
	for _, event := range process.streamEvents {
		if event, ok := event.(ContinuationEvent); ok {
			got = append(got, event)
		}
	}
	if len(got) != 1 || got[0].Continuation != "session-1" {
		t.Fatalf("continuation events = %#v, want first native ID once", got)
	}
	if process.result.Continuation != "session-final" {
		t.Fatalf("Result.Continuation = %q, want latest native ID", process.result.Continuation)
	}
}
