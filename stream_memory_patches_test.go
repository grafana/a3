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
