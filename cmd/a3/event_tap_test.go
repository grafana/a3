// Test overview:
//
// System under test: lossless CLI replay and process-event subscription shutdown.
// These tests exercise slow and late subscribers, asynchronous startup failures, and finished streams that never started.
// The suite protects streamed CLI output from dropped events and lifecycle hangs.

package main

import (
	"bytes"
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/grafana/a3"
)

func TestCLIProcessEventTapReplaysEveryEventToSlowSubscribers(t *testing.T) {
	t.Parallel()

	tap := newCLIConversationEventTap()
	ctx := tap.Hooks(context.Background(), a3.ConversationLifecycleEvent{
		Kind:    a3.ConversationLifecycleStarted,
		Started: a3.ConversationInfo{ID: "conversation-many-events"},
	})
	const eventCount = 1024
	subscribers := []<-chan a3.Event{
		tap.Subscribe("conversation-many-events"),
		tap.Subscribe("conversation-many-events"),
		tap.Subscribe("conversation-many-events"),
	}

	// Publish the complete burst before any subscriber reads. Event handling must
	// remain non-blocking without sacrificing journal entries.
	for index := 0; index < eventCount; index++ {
		typeOfEvent := a3.EventStdout
		if index%2 == 1 {
			typeOfEvent = a3.EventStderr
		}
		tap.Hooks(ctx, a3.ConversationLifecycleEvent{Kind: a3.ConversationLifecycleActivity, Activity: a3.Event{Type: typeOfEvent, Data: fmt.Sprintf("event-%04d", index)}})
	}
	tap.Hooks(ctx, a3.ConversationLifecycleEvent{Kind: a3.ConversationLifecycleActivity, Activity: a3.Event{Type: a3.EventExit, Data: "exit=0"}})

	for subscriberIndex, subscriber := range subscribers {
		var got []a3.Event
		for event := range subscriber {
			got = append(got, event)
		}
		if len(got) != eventCount+1 {
			t.Fatalf("subscriber %d received %d events, want %d", subscriberIndex, len(got), eventCount+1)
		}
		for index := 0; index < eventCount; index++ {
			want := fmt.Sprintf("event-%04d", index)
			wantType := a3.EventStdout
			if index%2 == 1 {
				wantType = a3.EventStderr
			}
			if got[index].Type != wantType || got[index].Data != want {
				t.Fatalf("subscriber %d event %d = %#v, want %s %q", subscriberIndex, index, got[index], wantType, want)
			}
		}
		if got[eventCount].Type != a3.EventExit || got[eventCount].Data != "exit=0" {
			t.Fatalf("subscriber %d terminal event = %#v", subscriberIndex, got[eventCount])
		}
	}
}

func TestCLIProcessEventTapLateSubscriberReplaysClosedJournal(t *testing.T) {
	t.Parallel()

	tap := newCLIConversationEventTap()
	ctx := tap.Hooks(context.Background(), a3.ConversationLifecycleEvent{
		Kind:    a3.ConversationLifecycleStarted,
		Started: a3.ConversationInfo{ID: "conversation-late"},
	})
	tap.Hooks(ctx, a3.ConversationLifecycleEvent{Kind: a3.ConversationLifecycleActivity, Activity: a3.Event{Type: a3.EventStdout, Data: "first"}})
	tap.Hooks(ctx, a3.ConversationLifecycleEvent{Kind: a3.ConversationLifecycleActivity, Activity: a3.Event{Type: a3.EventStderr, Data: "second"}})
	tap.Hooks(ctx, a3.ConversationLifecycleEvent{Kind: a3.ConversationLifecycleActivity, Activity: a3.Event{Type: a3.EventExit, Data: "exit=0"}})

	var got []a3.Event
	for event := range tap.Subscribe("conversation-late") {
		got = append(got, event)
	}
	if len(got) != 3 || got[0].Data != "first" || got[1].Data != "second" || got[2].Type != a3.EventExit {
		t.Fatalf("replayed events = %#v", got)
	}
}

func TestClientAskClosesEventSubscriptionWhenProcessStartFails(t *testing.T) {
	t.Parallel()

	tap := newCLIConversationEventTap()
	client := a3.New(a3.WithStateDir(t.TempDir()), a3.WithConversationHooks(tap.Hooks))
	t.Cleanup(func() {
		if err := client.Close(); err != nil {
			t.Error(err)
		}
	})
	request := a3.Request{
		Provider:    a3.Claude,
		Prompt:      "hello",
		CommandPath: filepath.Join(t.TempDir(), "missing-claude"),
	}
	var stdout, stderr bytes.Buffer
	done := make(chan error, 1)
	go func() {
		_, err := clientAsk(context.Background(), client, tap, request, &stdout, &stderr, true, true, false)
		done <- err
	}()

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("clientAsk error = nil, want process start failure")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("clientAsk hung waiting for the event subscription after process start failed")
	}
}

func TestCLIProcessEventTapClosesLateSubscriberAfterFinish(t *testing.T) {
	t.Parallel()

	tap := newCLIConversationEventTap()
	tap.Hooks(context.Background(), a3.ConversationLifecycleEvent{
		Kind:     a3.ConversationLifecycleFinished,
		Finished: a3.Result{ID: "never-started"},
	})

	select {
	case _, ok := <-tap.Subscribe("never-started"):
		if ok {
			t.Fatal("late subscriber received an event from an empty finished stream")
		}
	case <-time.After(time.Second):
		t.Fatal("late subscriber did not observe the finished stream")
	}
}
