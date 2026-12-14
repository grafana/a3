package a3

import (
	"context"
	"testing"
	"testing/synctest"
)

func TestSingleConsumerCancellationPreservesUndeliveredEvents(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		conversation := &Conversation{req: Request{SingleConsumerStream: true}, streamNotify: make(chan struct{})}
		conversation.appendStreamDelta("agent", "keep this")
		ctx, cancel := context.WithCancel(t.Context())
		first := conversation.StreamDeltas(ctx)
		synctest.Wait()
		cancel()
		for range first {
		}
		conversation.closeStream()
		var events []StreamEvent
		for event := range conversation.StreamDeltas(t.Context()) {
			events = append(events, event)
		}
		if len(events) != 1 {
			t.Fatalf("events = %#v, want the undelivered text", events)
		}
		event, ok := events[0].(TextEvent)
		if !ok || event.Delta != "keep this" {
			t.Fatalf("event = %#v, want the undelivered text", events[0])
		}
	})
}
