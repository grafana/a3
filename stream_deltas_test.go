package a3

import "testing"

func TestStreamDeltasPreservesReplay(t *testing.T) {
	c := &Conversation{streamNotify: make(chan struct{})}
	c.appendStreamDelta("a", "hello")
	c.appendStreamDelta("a", " world")
	c.closeStream()
	for _, deltas := range []bool{false, true} {
		var events <-chan StreamEvent
		if deltas {
			events = c.StreamDeltas(t.Context())
		} else {
			events = c.Stream(t.Context())
		}
		var n int
		for e := range events {
			v, ok := e.(TextEvent)
			if !ok {
				continue
			}
			if n >= 2 {
				t.Fatalf("extra text event: %+v", v)
			}
			wantText := []string{"hello", "hello world"}[n]
			if deltas {
				wantText = ""
			}
			if v.Text != wantText || v.Delta != []string{"hello", " world"}[n] || v.ID != "a" {
				t.Fatalf("event %d = %+v", n, v)
			}
			n++
		}
		if n != 2 {
			t.Fatalf("got %d text events, want 2", n)
		}
	}
}

func BenchmarkAppendAndStreamDeltas4096Chunks(b *testing.B) {
	piece := "0123456789abcdef" // 16 bytes * 4096 = 64 KiB reply
	b.ReportAllocs()
	for b.Loop() {
		conversation := &Conversation{req: Request{Provider: Claude}, streamNotify: make(chan struct{})}
		for range 4096 {
			conversation.appendStreamDelta("agent", piece)
		}
		conversation.closeStream()
		n := 0
		for event := range conversation.StreamDeltas(b.Context()) {
			if text, ok := event.(TextEvent); ok {
				n += len(text.Delta)
			}
		}
		if n != 4096*len(piece) {
			b.Fatalf("bytes = %d, want %d", n, 4096*len(piece))
		}
	}
}
