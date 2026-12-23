package a3

import (
	"context"
	"strings"
	"testing"
	"testing/synctest"
)

func TestBoundedHistoryPreservesReplyAndReportsGaps(t *testing.T) {
	c := &Conversation{req: Request{EventHistoryLimit: 3}, streamNotify: make(chan struct{})}
	for range 8 {
		c.appendStreamDelta("a", "x")
	}
	c.closeStream()
	if len(c.streamEvents) > 3 {
		t.Fatalf("retained %d events, want at most 3", len(c.streamEvents))
	}
	for range 2 {
		n := 0
		for e := range c.Stream(t.Context()) {
			if n == 0 {
				g, ok := e.(ReplayGapEvent)
				if !ok || g.DroppedEvents != 5 {
					t.Fatalf("first event = %+v, want gap of 5", e)
				}
			} else {
				v, ok := e.(TextEvent)
				if !ok || v.Text != strings.Repeat("x", 5+n) {
					t.Fatalf("event %d = %+v", n, e)
				}
			}
			n++
		}
		if n != 4 {
			t.Fatalf("events=%d", n)
		}
	}
	if c.streamMessage() != "xxxxxxxx" {
		t.Fatal("retention discarded the final reply")
	}
}

func TestSessionOptionsReplayOwnsNestedParameters(t *testing.T) {
	c := &Conversation{streamNotify: make(chan struct{})}
	c.appendSimpleStreamEvent(SessionOptionsEvent{SessionOptions: SessionOptions{Models: []SessionChoice{{ID: "m", Params: []SessionParam{{ID: "effort", Values: []SessionChoice{{ID: "high"}}}}}}}})
	c.closeStream()
	for e := range c.Stream(t.Context()) {
		v := e.(SessionOptionsEvent)
		v.Models[0].Params[0].Values[0].ID = "mutated"
	}
	for e := range c.Stream(t.Context()) {
		v := e.(SessionOptionsEvent)
		if v.Models[0].Params[0].Values[0].ID != "high" {
			t.Fatal("subscriber mutated retained session metadata")
		}
	}
}

func TestNegativeEventHistoryLimitIsRejected(t *testing.T) {
	_, err := New().Start(context.Background(), Request{Provider: TestEcho, EventHistoryLimit: -1})
	if err == nil || !strings.Contains(err.Error(), "event history limit") {
		t.Fatalf("want event history limit validation error, got %v", err)
	}
}

func TestExactCommandRejectsNegativeEventHistoryLimit(t *testing.T) {
	_, err := New().StartCommand(context.Background(), Request{EventHistoryLimit: -1}, CommandSpec{Path: "missing-executable"})
	if err == nil || !strings.Contains(err.Error(), "event history limit") {
		t.Fatalf("want retention validation before process launch, got %v", err)
	}
}

// Unlike the replay test above, both subscriptions stay active during eviction.
func TestBoundedHistoryConcurrentReaders(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := &Conversation{req: Request{EventHistoryLimit: 3}, streamNotify: make(chan struct{})}
		fast := c.Stream(t.Context())
		stalledCtx, cancelStalled := context.WithCancel(t.Context())
		defer cancelStalled()
		stalled := c.Stream(stalledCtx)
		for _, delta := range []string{"a", "b", "c", "d", "e", "f"} {
			c.appendStreamDelta("agent", delta)
			if event := requireStreamEventType[TextEvent](t, fast); event.Delta != delta {
				t.Fatalf("fast reader=%+v, want %q", event, delta)
			}
			// Settle all subscription goroutines, including the stalled send of "a".
			synctest.Wait()
		}
		if event := requireStreamEventType[TextEvent](t, stalled); event.Delta != "a" {
			t.Fatalf("in-flight event=%+v", event)
		}
		if gap := requireStreamEventType[ReplayGapEvent](t, stalled); gap.DroppedEvents != 2 {
			t.Fatalf("gap=%+v, want two evicted events (b,c)", gap)
		}
		for _, delta := range []string{"d", "e", "f"} {
			if event := requireStreamEventType[TextEvent](t, stalled); event.Delta != delta {
				t.Fatalf("stalled reader=%+v, want %q", event, delta)
			}
		}
		synctest.Wait()
		c.appendStreamDelta("agent", "g")
		if event := requireStreamEventType[TextEvent](t, fast); event.Delta != "g" {
			t.Fatalf("fast reader=%+v", event)
		}
		synctest.Wait()
		// Cancellation releases a reader blocked sending, without stopping its peer.
		cancelStalled()
		synctest.Wait()
		if event, ok := <-stalled; ok {
			t.Fatalf("cancelled reader delivered %+v", event)
		}
		c.appendStreamDelta("agent", "h")
		if event := requireStreamEventType[TextEvent](t, fast); event.Delta != "h" || event.Text != "abcdefgh" {
			t.Fatalf("unaffected reader=%+v", event)
		}
		c.closeStream()
		if event, ok := <-fast; ok {
			t.Fatalf("unexpected final event: %+v", event)
		}
		late := c.Stream(t.Context())
		if gap := requireStreamEventType[ReplayGapEvent](t, late); gap.DroppedEvents != 5 {
			t.Fatalf("late gap=%+v, want five evicted events", gap)
		}
		for _, delta := range []string{"f", "g", "h"} {
			if event := requireStreamEventType[TextEvent](t, late); event.Delta != delta {
				t.Fatalf("late reader=%+v, want %q", event, delta)
			}
		}
		if event, ok := <-late; ok {
			t.Fatalf("unexpected late event: %+v", event)
		}
		if got := c.streamMessage(); got != "abcdefgh" {
			t.Fatalf("final reply=%q", got)
		}
	})
}
