package main

import (
	"context"
	"sync"
	"time"

	"github.com/grafana/a3"
)

type cliConversationEventTap struct {
	mu      sync.Mutex
	streams map[string]*cliConversationEventStream
}

type cliConversationEventStream struct {
	events      []a3.Event
	notify      chan struct{}
	subscribers int
	closed      bool
}

type cliConversationEventTapKey struct{}

func newCLIConversationEventTap() *cliConversationEventTap {
	return &cliConversationEventTap{streams: make(map[string]*cliConversationEventStream)}
}

func (t *cliConversationEventTap) Hooks(ctx context.Context, event a3.ConversationLifecycleEvent) context.Context {
	switch event.Kind {
	case a3.ConversationLifecycleStarted:
		return t.started(ctx, event.Started)
	case a3.ConversationLifecycleActivity:
		t.activity(ctx, event.Activity)
	case a3.ConversationLifecycleFinished:
		t.finished(ctx, event.Finished)
	}
	return ctx
}

func (t *cliConversationEventTap) started(ctx context.Context, info a3.ConversationInfo) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	t.mu.Lock()
	t.streamLocked(info.ID)
	t.mu.Unlock()
	return context.WithValue(ctx, cliConversationEventTapKey{}, info.ID)
}

func (t *cliConversationEventTap) activity(ctx context.Context, event a3.Event) {
	id, _ := ctx.Value(cliConversationEventTapKey{}).(string)
	if id == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	stream := t.streamLocked(id)
	if stream.closed {
		return
	}
	stream.events = append(stream.events, event)
	t.notifyStreamLocked(stream)
	if event.Type == a3.EventExit {
		t.closeStreamLocked(stream)
	}
}

func (t *cliConversationEventTap) finished(ctx context.Context, result a3.Result) {
	id, _ := ctx.Value(cliConversationEventTapKey{}).(string)
	if id == "" {
		id = result.ID
	}
	if id == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	stream := t.streamLocked(id)
	t.closeStreamLocked(stream)
	if stream.subscribers == 0 {
		go t.deleteClosedAfter(id, time.Second)
	}
}

func (t *cliConversationEventTap) Subscribe(id string) <-chan a3.Event {
	t.mu.Lock()
	stream := t.streamLocked(id)
	stream.subscribers++
	out := make(chan a3.Event)
	t.mu.Unlock()
	go t.follow(id, stream, out)
	return out
}

// Close completes a CLI-owned subscription when the conversation never reached
// its started callback, such as an asynchronous executable start failure.
func (t *cliConversationEventTap) Close(id string) {
	if id == "" {
		return
	}
	t.mu.Lock()
	stream := t.streamLocked(id)
	t.closeStreamLocked(stream)
	if stream.subscribers == 0 {
		go t.deleteClosedAfter(id, time.Second)
	}
	t.mu.Unlock()
}

func (t *cliConversationEventTap) follow(id string, stream *cliConversationEventStream, out chan<- a3.Event) {
	defer close(out)
	defer t.unsubscribe(id, stream)

	for index := 0; ; {
		t.mu.Lock()
		if index < len(stream.events) {
			event := stream.events[index]
			index++
			t.mu.Unlock()
			out <- event
			continue
		}
		if stream.closed {
			t.mu.Unlock()
			return
		}
		notify := stream.notify
		t.mu.Unlock()
		<-notify
	}
}

func (t *cliConversationEventTap) unsubscribe(id string, stream *cliConversationEventStream) {
	t.mu.Lock()
	defer t.mu.Unlock()
	stream.subscribers--
	if stream.closed && stream.subscribers == 0 && t.streams[id] == stream {
		delete(t.streams, id)
	}
}

func (t *cliConversationEventTap) streamLocked(id string) *cliConversationEventStream {
	stream := t.streams[id]
	if stream == nil {
		stream = &cliConversationEventStream{notify: make(chan struct{})}
		t.streams[id] = stream
	}
	return stream
}

func (t *cliConversationEventTap) notifyStreamLocked(stream *cliConversationEventStream) {
	close(stream.notify)
	stream.notify = make(chan struct{})
}

func (t *cliConversationEventTap) closeStreamLocked(stream *cliConversationEventStream) {
	if stream.closed {
		return
	}
	stream.closed = true
	close(stream.notify)
	stream.notify = nil
}

func (t *cliConversationEventTap) deleteClosedAfter(id string, d time.Duration) {
	timer := time.NewTimer(d)
	defer timer.Stop()
	<-timer.C

	t.mu.Lock()
	defer t.mu.Unlock()
	stream := t.streams[id]
	if stream != nil && stream.closed && stream.subscribers == 0 {
		delete(t.streams, id)
	}
}
