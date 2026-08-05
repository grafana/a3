// Test overview:
//
// System under test: the ordered, replayable process event stream exposed by package a3.
// These tests exercise replay, live delivery, subscriber cancellation, activity settlement, and Unicode text offsets.
// The suite protects event ordering and independent subscriber behavior across process lifecycles.

package a3

import (
	"context"
	"reflect"
	"testing"
	"time"
)

func TestActivitiesReplayThenFollowLive(t *testing.T) {
	t.Parallel()

	process := newActivityTestProcess()
	first := ActivityEvent{ID: "command-1", Kind: ActivityKindCommand, Status: ActivityStatusRunning, Label: "go test ./..."}
	second := ActivityEvent{ID: "command-1", Kind: ActivityKindCommand, Status: ActivityStatusCompleted, Label: "go test ./..."}
	process.appendActivity(first)

	events := process.Stream(context.Background())
	if got := receiveActivity(t, events); !reflect.DeepEqual(got, first) {
		t.Fatalf("replayed event = %#v, want %#v", got, first)
	}
	process.appendActivity(second)
	if got := receiveActivity(t, events); !reflect.DeepEqual(got, second) {
		t.Fatalf("live event = %#v, want %#v", got, second)
	}
	process.closeStream()
	if _, ok := <-events; ok {
		t.Fatal("activity stream remained open after process completion")
	}
}

func TestCancelingActivitySubscriberDoesNotAffectOthers(t *testing.T) {
	t.Parallel()

	process := newActivityTestProcess()
	detachedCtx, detach := context.WithCancel(context.Background())
	detached := process.Stream(detachedCtx)
	follower := process.Stream(context.Background())
	detach()
	select {
	case _, ok := <-detached:
		if ok {
			t.Fatal("detached subscriber received an event")
		}
	case <-time.After(time.Second):
		t.Fatal("detached subscriber did not close")
	}

	want := ActivityEvent{ID: "file-1", Kind: ActivityKindFileChange, Status: ActivityStatusRunning}
	process.appendActivity(want)
	if got := receiveActivity(t, follower); !reflect.DeepEqual(got, want) {
		t.Fatalf("remaining subscriber event = %#v, want %#v", got, want)
	}
	process.closeStream()
}

func TestActivityTextOffsetCountsUnicodeRunes(t *testing.T) {
	t.Parallel()

	process := newActivityTestProcess()
	process.appendStreamDelta("message-1", "Hi, 世界 👋")
	process.appendActivityAtCurrentText(ActivityEvent{ID: "command-1", Kind: ActivityKindCommand, Status: ActivityStatusRunning})
	process.appendStreamDelta("message-1", "!")

	event := receiveActivity(t, process.Stream(context.Background()))
	if event.TextOffset != 8 {
		t.Fatalf("TextOffset = %d, want 8 Unicode runes", event.TextOffset)
	}
	process.closeStream()
}

func newActivityTestProcess() *Conversation {
	return &Conversation{
		streamNotify: make(chan struct{}),
	}
}

func receiveActivity(t *testing.T, events <-chan StreamEvent) ActivityEvent {
	t.Helper()
	for {
		select {
		case raw, ok := <-events:
			if !ok {
				t.Fatal("activity stream closed early")
			}
			if event, ok := raw.(ActivityEvent); ok {
				return event
			}
		case <-time.After(time.Second):
			t.Fatal("timed out waiting for activity")
			return ActivityEvent{}
		}
	}
}
