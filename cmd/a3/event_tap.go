package main

import (
	"context"
	"sync"
	"time"

	"github.com/grafana/a3/pkg/a3"
)

type cliProcessEventTap struct {
	mu      sync.Mutex
	streams map[string]*cliProcessEventStream
}

type cliProcessEventStream struct {
	events      []a3.Event
	notify      chan struct{}
	subscribers int
	closed      bool
}

type cliProcessEventTapKey struct{}

func newCLIProcessEventTap() *cliProcessEventTap {
	return &cliProcessEventTap{streams: make(map[string]*cliProcessEventStream)}
}

func (t *cliProcessEventTap) Started(ctx context.Context, info a3.ProcessInfo) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	t.mu.Lock()
	t.streamLocked(info.ID)
	t.mu.Unlock()
	return context.WithValue(ctx, cliProcessEventTapKey{}, info.ID)
}

func (t *cliProcessEventTap) Event(ctx context.Context, event a3.Event) {
	id, _ := ctx.Value(cliProcessEventTapKey{}).(string)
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

func (t *cliProcessEventTap) Finished(ctx context.Context, result a3.Result) {
	id, _ := ctx.Value(cliProcessEventTapKey{}).(string)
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

func (t *cliProcessEventTap) Subscribe(id string) <-chan a3.Event {
	t.mu.Lock()
	stream := t.streamLocked(id)
	stream.subscribers++
	out := make(chan a3.Event)
	t.mu.Unlock()
	go t.follow(id, stream, out)
	return out
}

// Close completes a CLI-owned subscription when the process never reached the
// Started callback, such as an asynchronous executable start failure.
func (t *cliProcessEventTap) Close(id string) {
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

func (t *cliProcessEventTap) follow(id string, stream *cliProcessEventStream, out chan<- a3.Event) {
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

func (t *cliProcessEventTap) unsubscribe(id string, stream *cliProcessEventStream) {
	t.mu.Lock()
	defer t.mu.Unlock()
	stream.subscribers--
	if stream.closed && stream.subscribers == 0 && t.streams[id] == stream {
		delete(t.streams, id)
	}
}

func (t *cliProcessEventTap) streamLocked(id string) *cliProcessEventStream {
	stream := t.streams[id]
	if stream == nil {
		stream = &cliProcessEventStream{notify: make(chan struct{})}
		t.streams[id] = stream
	}
	return stream
}

func (t *cliProcessEventTap) notifyStreamLocked(stream *cliProcessEventStream) {
	close(stream.notify)
	stream.notify = make(chan struct{})
}

func (t *cliProcessEventTap) closeStreamLocked(stream *cliProcessEventStream) {
	if stream.closed {
		return
	}
	stream.closed = true
	close(stream.notify)
	stream.notify = nil
}

func (t *cliProcessEventTap) deleteClosedAfter(id string, d time.Duration) {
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
