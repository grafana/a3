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
	subscribers []chan a3.Event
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
	for _, subscriber := range stream.subscribers {
		select {
		case subscriber <- event:
		default:
		}
	}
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
	stream := t.streams[id]
	if stream == nil {
		return
	}
	t.closeStreamLocked(stream)
	if len(stream.subscribers) == 0 {
		go t.deleteClosedAfter(id, time.Second)
	}
}

func (t *cliProcessEventTap) Subscribe(id string) <-chan a3.Event {
	t.mu.Lock()
	defer t.mu.Unlock()
	stream := t.streams[id]
	if stream == nil {
		out := make(chan a3.Event)
		close(out)
		return out
	}
	out := make(chan a3.Event, len(stream.events)+64)
	for _, event := range stream.events {
		out <- event
	}
	if stream.closed {
		close(out)
		delete(t.streams, id)
		return out
	}
	stream.subscribers = append(stream.subscribers, out)
	return out
}

func (t *cliProcessEventTap) streamLocked(id string) *cliProcessEventStream {
	stream := t.streams[id]
	if stream == nil {
		stream = &cliProcessEventStream{}
		t.streams[id] = stream
	}
	return stream
}

func (t *cliProcessEventTap) closeStreamLocked(stream *cliProcessEventStream) {
	if stream.closed {
		return
	}
	stream.closed = true
	for _, subscriber := range stream.subscribers {
		close(subscriber)
	}
	stream.subscribers = nil
}

func (t *cliProcessEventTap) deleteClosedAfter(id string, d time.Duration) {
	timer := time.NewTimer(d)
	defer timer.Stop()
	<-timer.C

	t.mu.Lock()
	defer t.mu.Unlock()
	stream := t.streams[id]
	if stream != nil && stream.closed {
		delete(t.streams, id)
	}
}
