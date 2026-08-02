// Test overview:
//
// System under test: internal UIMessage chunk and SSE encoding.
// These tests lock down headers, frame ordering, termination, named data, and
// fixtures shared with the real Vercel AI SDK consumer test.

package aiui

import (
	"bufio"
	"encoding/json"
	"net/http/httptest"
	"os"
	"testing"
)

func TestSSEWriterWritesVercelUIMessageStream(t *testing.T) {
	t.Parallel()

	response := httptest.NewRecorder()
	stream, err := newSSEWriter(response)
	if err != nil {
		t.Fatal(err)
	}
	chunks := []chunk{
		startChunk("assistant-1", map[string]any{"model": "a3"}),
		{Type: chunkStartStep},
		{Type: chunkTextStart, ID: "text-1"},
		{Type: chunkTextDelta, ID: "text-1", Delta: "hello"},
		{Type: chunkTextEnd, ID: "text-1"},
		{Type: chunkFinishStep},
		finishChunk("stop", nil),
	}
	for _, chunk := range chunks {
		if err := stream.writeChunk(chunk); err != nil {
			t.Fatal(err)
		}
	}
	if err := stream.close(); err != nil {
		t.Fatal(err)
	}
	if err := stream.close(); err != nil {
		t.Fatal(err)
	}

	wantBytes, err := os.ReadFile("testdata/ui-message-stream.sse")
	if err != nil {
		t.Fatal(err)
	}
	want := string(wantBytes) + "\n"
	if got := response.Body.String(); got != want {
		t.Fatalf("body:\n%s\nwant:\n%s", got, want)
	}
	if got := response.Header().Get("Content-Type"); got != "text/event-stream" {
		t.Fatalf("Content-Type = %q", got)
	}
	if got := response.Header().Get("x-vercel-ai-ui-message-stream"); got != "v1" {
		t.Fatalf("protocol header = %q", got)
	}
	if got := response.Header().Get("X-Accel-Buffering"); got != "no" {
		t.Fatalf("X-Accel-Buffering = %q", got)
	}
}

func TestChunkVariantsMatchCrossLanguageFixture(t *testing.T) {
	t.Parallel()

	data, err := newDataChunk(Data{Name: "status", ID: "status-1", Value: map[string]any{"state": "running"}, Transient: true})
	if err != nil {
		t.Fatal(err)
	}
	chunks := []chunk{
		startChunk("assistant-1", nil),
		data,
		{Type: chunkStartStep},
		{Type: chunkTextStart, ID: "text-1"},
		{Type: chunkTextDelta, ID: "text-1", Delta: "hello"},
		{Type: chunkTextEnd, ID: "text-1"},
		{Type: chunkFinishStep},
		{Type: chunkError, ErrorText: "safe error"},
		finishChunk("error", nil),
		{Type: chunkAbort, Reason: "user cancelled"},
	}

	fixture, err := os.Open("testdata/ui-message-chunks.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer fixture.Close()
	scanner := bufio.NewScanner(fixture)
	for i, chunk := range chunks {
		if !scanner.Scan() {
			t.Fatalf("fixture ended before chunk %d", i)
		}
		got, err := json.Marshal(chunk)
		if err != nil {
			t.Fatal(err)
		}
		if want := scanner.Text(); string(got) != want {
			t.Fatalf("chunk %d = %s, want %s", i, got, want)
		}
	}
	if scanner.Scan() {
		t.Fatalf("fixture contains unexpected chunk %q", scanner.Text())
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
}

func TestDataChunkUsesNamedVercelType(t *testing.T) {
	t.Parallel()

	chunk, err := newDataChunk(Data{Name: "queue", Value: "waiting", Transient: true})
	if err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	stream, err := newSSEWriter(response)
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.writeChunk(chunk); err != nil {
		t.Fatal(err)
	}
	if got, want := response.Body.String(), "data: {\"type\":\"data-queue\",\"data\":\"waiting\",\"transient\":true}\n\n"; got != want {
		t.Fatalf("body = %q, want %q", got, want)
	}

	for _, name := range []string{"", "data-already-prefixed", "not valid"} {
		if _, err := newDataChunk(Data{Name: name}); err == nil {
			t.Fatalf("newDataChunk(%q) succeeded", name)
		}
	}
}
