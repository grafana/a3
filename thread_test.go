package a3

import (
	"context"
	"reflect"
	"testing"
	"time"
)

func TestThreadsReplayUpdatesAndAttributeOutput(t *testing.T) {
	t.Parallel()

	conversation := newActivityTestProcess()
	running := ThreadEvent{ID: "child-1", Status: ThreadStatusRunning}
	completed := ThreadEvent{ID: "child-1", Status: ThreadStatusCompleted}
	conversation.appendThread(running)
	conversation.appendThread(running)
	conversation.appendStreamDeltaForThread("message-1", "child text", "child-1")
	conversation.appendActivityAtCurrentText(ActivityEvent{
		ID: "tool-1", ThreadID: "child-1", Kind: ActivityKindTool, Status: ActivityStatusRunning,
	})
	conversation.appendThread(completed)
	conversation.closeStream()

	var got []StreamEvent
	for event := range conversation.Stream(context.Background()) {
		got = append(got, event)
	}
	want := []StreamEvent{
		running,
		TextEvent{ID: "message-1", ThreadID: "child-1", Text: "child text", Delta: "child text"},
		ActivityEvent{ID: "tool-1", ThreadID: "child-1", Kind: ActivityKindTool, Status: ActivityStatusRunning, TextOffset: 10},
		completed,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("events = %#v, want %#v", got, want)
	}
}

func TestThreadParentCanBeAnotherChild(t *testing.T) {
	t.Parallel()

	conversation := newActivityTestProcess()
	want := ThreadEvent{ID: "grandchild", ParentID: "child", Status: ThreadStatusRunning}
	conversation.appendThread(want)
	conversation.closeStream()

	select {
	case got := <-conversation.Stream(context.Background()):
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("event = %#v, want %#v", got, want)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for thread event")
	}
}

func TestActiveThreadsSettleWhenConversationEnds(t *testing.T) {
	t.Parallel()

	conversation := newActivityTestProcess()
	conversation.appendThread(ThreadEvent{ID: "child", Status: ThreadStatusRunning})
	conversation.settleThreads(ThreadStatusFailed)
	conversation.closeStream()

	var got []ThreadEvent
	for raw := range conversation.Stream(context.Background()) {
		if event, ok := raw.(ThreadEvent); ok {
			got = append(got, event)
		}
	}
	want := []ThreadEvent{
		{ID: "child", Status: ThreadStatusRunning},
		{ID: "child", Status: ThreadStatusFailed},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("threads = %#v, want %#v", got, want)
	}
}
