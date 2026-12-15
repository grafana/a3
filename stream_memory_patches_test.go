// Tests for the text journal and delta-only stream.

package a3

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestStreamReconstructsPrefixesAndStreamDeltasSkipsCopies(t *testing.T) {
	conversation := &Conversation{req: Request{Provider: Claude}, streamNotify: make(chan struct{})}
	const chunks = 512
	piece := "0123456789abcdef" // 16 bytes
	for range chunks {
		conversation.appendStreamDelta("agent", piece)
	}
	conversation.appendThreadDeltaLocked("child", "sub-", "t1")
	conversation.appendThreadDeltaLocked("child", "reply", "t1")
	conversation.closeStream()

	wantFull := strings.Repeat(piece, chunks)
	if got := conversation.streamMessage(); got != wantFull {
		t.Fatalf("streamMessage length = %d, want %d", len(got), len(wantFull))
	}

	// Stream() preserves full cumulative Text prefixes on every TextEvent.
	var rootCount int
	var lastRootText, lastChildText string
	for event := range conversation.Stream(context.Background()) {
		text, ok := event.(TextEvent)
		if !ok {
			continue
		}
		if text.ThreadID == "" {
			rootCount++
			if len(text.Text) != rootCount*len(piece) {
				t.Fatalf("root event %d Text len = %d, want %d", rootCount, len(text.Text), rootCount*len(piece))
			}
			lastRootText = text.Text
		} else if text.ThreadID == "t1" {
			lastChildText = text.Text
		}
	}
	if lastRootText != wantFull {
		t.Fatalf("Stream last root Text mismatch")
	}
	if lastChildText != "sub-reply" {
		t.Fatalf("Stream last child Text = %q, want %q", lastChildText, "sub-reply")
	}

	// StreamDeltas() delivers identical deltas without O(N^2) prefix strings.
	var rebuilt strings.Builder
	var childRebuilt strings.Builder
	for event := range conversation.StreamDeltas(context.Background()) {
		text, ok := event.(TextEvent)
		if !ok {
			continue
		}
		if text.Text != "" {
			t.Fatalf("StreamDeltas emitted non-empty prefix Text (%d bytes)", len(text.Text))
		}
		if text.ThreadID == "" {
			rebuilt.WriteString(text.Delta)
		} else if text.ThreadID == "t1" {
			childRebuilt.WriteString(text.Delta)
		}
	}
	if rebuilt.String() != wantFull {
		t.Fatalf("StreamDeltas root mismatch")
	}
	if childRebuilt.String() != "sub-reply" {
		t.Fatalf("StreamDeltas child = %q, want %q", childRebuilt.String(), "sub-reply")
	}
}

func TestDiscardOutputAndOnStdoutLineStreamWithoutBuffering(t *testing.T) {
	t.Parallel()
	var seen int
	var seenBytes int
	conversation := &Conversation{
		req: Request{
			Provider:      Claude,
			DiscardOutput: true,
			OnStdoutLine: func(line string) {
				seen++
				seenBytes += len(line)
			},
		},
		events:       make(chan Event, 16),
		streamNotify: make(chan struct{}),
	}

	line := strings.Repeat("x", 4096)
	const count = 256 // 1 MiB of stdout lines
	for range count {
		conversation.emit(Event{Type: EventStdout, Time: time.Now(), Data: line})
	}
	if got := conversation.stdout.Len(); got != 0 {
		t.Fatalf("stdout buffer len = %d with DiscardOutput=true, want 0", got)
	}
	if seen != count || seenBytes != count*len(line) {
		t.Fatalf("OnStdoutLine saw %d lines / %d bytes, want %d / %d", seen, seenBytes, count, count*len(line))
	}

	// Stderr is bounded to maxCapturedStderrBytes and retains the trailing lines.
	const stderrLines = 200
	errChunk := strings.Repeat("e", 4096)
	for i := range stderrLines {
		conversation.emit(Event{Type: EventStderr, Time: time.Now(), Data: fmt.Sprintf("%04d:%s", i, errChunk)})
	}
	gotStderr := conversation.stderr.takeString()
	if len(gotStderr) > maxCapturedStderrBytes {
		t.Fatalf("stderr len = %d, want <= %d", len(gotStderr), maxCapturedStderrBytes)
	}
	if !strings.Contains(gotStderr, fmt.Sprintf("%04d:", stderrLines-1)) {
		t.Fatalf("stderr tail missing final line")
	}
	if len(conversation.stderr.buf) != 0 {
		t.Fatalf("stderr buffer not released after takeString()")
	}
}
func TestSingleConsumerStreamCompactsConsumedEvents(t *testing.T) {
	t.Parallel()
	conversation := &Conversation{
		req: Request{
			Provider:             Claude,
			SingleConsumerStream: true,
		},
		streamNotify: make(chan struct{}),
	}

	stream := conversation.StreamDeltas(context.Background())

	const total = 2000
	done := make(chan int, 1)
	go func() {
		count := 0
		for range stream {
			count++
		}
		done <- count
	}()

	for i := range total {
		conversation.appendStreamDelta("agent", fmt.Sprintf("chunk-%d", i))
	}
	// Verify interaction append/replace remains index-safe after prefix compaction.
	idx := conversation.appendInteractionStreamEvent(InteractionEvent{ID: "i-1", Title: "before"})
	conversation.replaceInteractionStreamEvent(idx, InteractionEvent{ID: "i-1", Title: "after"})
	conversation.closeStream()

	got := <-done
	if got != total+1 {
		t.Fatalf("received %d events, want %d", got, total+1)
	}

	conversation.streamMu.Lock()
	remaining := len(conversation.streamEvents)
	textLen := len(conversation.streamText)
	threadTextLen := len(conversation.streamThreadText)
	conversation.streamMu.Unlock()

	if remaining != 0 {
		t.Fatalf("streamEvents retained %d elements after single-consumer drain, want 0", remaining)
	}
	if textLen != 0 || threadTextLen != 0 {
		t.Fatalf("streamText (%d) or streamThreadText (%d) retained after closeStream", textLen, threadTextLen)
	}
}

func TestSingleConsumerStreamGuardsSecondSubscriber(t *testing.T) {
	t.Parallel()
	conversation := &Conversation{
		req: Request{
			Provider:             Claude,
			SingleConsumerStream: true,
		},
		streamNotify: make(chan struct{}),
	}

	first := conversation.StreamDeltas(context.Background())
	for i := range 10 {
		conversation.appendStreamDelta("agent", fmt.Sprintf("early-%d", i))
	}
	// Drain a few events on the first subscriber before a second subscriber attaches.
	for range 5 {
		if ev := <-first; ev == nil {
			t.Fatal("first subscriber received nil event")
		}
	}

	// Second subscriber pauses prefix compaction without leaving nil holes,
	// so unconsumed interaction settlements are preserved.
	secondCtx, cancelSecond := context.WithCancel(context.Background())
	second := conversation.StreamDeltas(secondCtx)
	interactionIdx := conversation.appendInteractionStreamEvent(InteractionEvent{ID: "i-multi", Title: "pending"})
	conversation.replaceInteractionStreamEvent(interactionIdx, InteractionEvent{ID: "i-multi", Title: "settled"})

	for i := range 10 {
		conversation.appendStreamDelta("agent", fmt.Sprintf("mid-%d", i))
	}
	// Drain until the second subscriber receives the settled interaction, then cancel it.
	var sawSettled bool
	for !sawSettled {
		ev, ok := <-second
		if !ok {
			t.Fatal("second subscriber closed before receiving settled interaction")
		}
		if ev == nil {
			t.Fatal("second subscriber received nil event")
		}
		if ie, ok := ev.(InteractionEvent); ok && ie.ID == "i-multi" {
			if ie.Title != "settled" {
				t.Fatalf("second subscriber interaction title = %q, want settled", ie.Title)
			}
			sawSettled = true
		}
	}
	cancelSecond()
	for range second {
	}

	// After the second subscriber exits, streamReaders drops back to 1 and compaction resumes.
	for i := range 20 {
		conversation.appendStreamDelta("agent", fmt.Sprintf("late-%d", i))
	}
	conversation.closeStream()

	firstCount := 5
	for ev := range first {
		if ev == nil {
			t.Fatal("first subscriber received nil event")
		}
		firstCount++
	}
	if firstCount != 41 {
		t.Fatalf("first subscriber received %d events, want 41", firstCount)
	}

	conversation.streamMu.Lock()
	remaining := len(conversation.streamEvents)
	readers := conversation.streamReaders
	conversation.streamMu.Unlock()
	if remaining != 0 {
		t.Fatalf("streamEvents retained %d elements after returning to single subscriber, want 0", remaining)
	}
	if readers != 0 {
		t.Fatalf("streamReaders = %d after all subscribers exited, want 0", readers)
	}
}
