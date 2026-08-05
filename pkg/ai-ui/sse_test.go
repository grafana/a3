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
	"time"

	"github.com/grafana/a3"
)

func TestSSEWriterWritesVercelUIMessageStream(t *testing.T) {
	t.Parallel()

	response := httptest.NewRecorder()
	stream, err := newSSEWriter(response)
	if err != nil {
		t.Fatal(err)
	}
	running, err := newDataChunk(Data{
		Name: "activity",
		ID:   "command-1",
		Value: activityData{
			Kind: a3.ActivityKindCommand, Status: a3.StatusRunning,
			Label: "go test ./...", Detail: "running tests", TextOffset: 6,
			Time: time.Date(2026, time.August, 2, 21, 30, 0, 0, time.UTC),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	completed, err := newDataChunk(Data{
		Name: "activity",
		ID:   "command-1",
		Value: activityData{
			Kind: a3.ActivityKindCommand, Status: a3.StatusCompleted,
			Label: "go test ./...", Detail: "tests passed", TextOffset: 6,
			Time: time.Date(2026, time.August, 2, 21, 30, 1, 0, time.UTC),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	runningConversation, err := newDataChunk(Data{
		Name: "conversation",
		ID:   "a3-conversation-1",
		Value: conversationData{
			State: a3.ConversationStateRunning, Provider: a3.Codex,
			Capabilities: conversationCapabilitiesData{Interrupt: true},
			PID:          43122, PGID: 43122, ExitCode: -1,
			Time: time.Date(2026, time.August, 4, 22, 0, 1, 0, time.UTC),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	completedConversation, err := newDataChunk(Data{
		Name: "conversation",
		ID:   "a3-conversation-1",
		Value: conversationData{
			State: a3.ConversationStateCompleted, Provider: a3.Codex,
			Capabilities: conversationCapabilitiesData{Interrupt: true},
			PID:          43122, PGID: 43122, ExitCode: 0,
			Time: time.Date(2026, time.August, 4, 22, 0, 2, 0, time.UTC),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	lane, err := newDataChunk(Data{
		Name: "lane-status", ID: "lane-1", Value: map[string]any{"phase": "queued"},
	})
	if err != nil {
		t.Fatal(err)
	}
	chunks := []chunk{
		startChunk("assistant-1", map[string]any{"state": "partial"}),
		{Type: chunkStartStep},
		lane,
		runningConversation,
		{Type: chunkTextStart, ID: "text-1"},
		{Type: chunkTextDelta, ID: "text-1", Delta: "hello "},
		running,
		{Type: chunkTextDelta, ID: "text-1", Delta: "world"},
		completed,
		completedConversation,
		{Type: chunkTextEnd, ID: "text-1"},
		{Type: chunkFinishStep},
		finishChunk("stop", map[string]any{"state": "settled"}),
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
	failedConversation, err := newDataChunk(Data{
		Name: "conversation",
		ID:   "conversation-failed",
		Value: conversationData{
			State: a3.ConversationStateFailed, Provider: a3.Claude,
			Capabilities: conversationCapabilitiesData{},
			PID:          43123, PGID: 43123, ExitCode: 7,
			Time: time.Date(2026, time.August, 4, 22, 1, 0, 0, time.UTC),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	stoppedConversation, err := newDataChunk(Data{
		Name: "conversation",
		ID:   "conversation-stopped",
		Value: conversationData{
			State: a3.ConversationStateStopped, Provider: a3.Pi,
			Capabilities: conversationCapabilitiesData{FollowUp: true},
			ExitCode:     -1, Time: time.Date(2026, time.August, 4, 22, 2, 0, 0, time.UTC),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	chunks := []chunk{
		startChunk("assistant-1", nil),
		data,
		failedConversation,
		stoppedConversation,
		{Type: chunkStartStep},
		{Type: chunkTextStart, ID: "text-1"},
		{Type: chunkTextDelta, ID: "text-1", Delta: "hello"},
		{Type: chunkTextEnd, ID: "text-1"},
		{Type: chunkFinishStep},
		{Type: chunkError, ErrorText: "safe error"},
		finishChunk("error", nil),
		{Type: chunkAbort, Reason: "user cancelled"},
		toolInputAvailableChunk("interaction-1", "a3_interaction", "Input required", map[string]any{"kind": "question"}),
		toolApprovalRequestChunk("interaction-1-approval", "interaction-1"),
		toolOutputAvailableChunk("interaction-1", map[string]any{"redacted": true}),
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

func TestToolChunksMatchAISDKSeven(t *testing.T) {
	t.Parallel()

	chunks := []struct {
		chunk chunk
		want  string
	}{
		{
			chunk: toolInputAvailableChunk(
				"interaction-1", "a3_interaction", "Run command?",
				map[string]any{"kind": "permission"},
			),
			want: `{"type":"tool-input-available","toolCallId":"interaction-1","toolName":"a3_interaction","input":{"kind":"permission"},"dynamic":true,"title":"Run command?"}`,
		},
		{
			chunk: toolApprovalRequestChunk("interaction-1-approval", "interaction-1"),
			want:  `{"type":"tool-approval-request","approvalId":"interaction-1-approval","toolCallId":"interaction-1"}`,
		},
		{
			chunk: toolOutputAvailableChunk("interaction-2", map[string]any{"redacted": true}),
			want:  `{"type":"tool-output-available","toolCallId":"interaction-2","output":{"redacted":true},"dynamic":true}`,
		},
	}

	for i, tt := range chunks {
		got, err := json.Marshal(tt.chunk)
		if err != nil {
			t.Fatalf("chunk %d: %v", i, err)
		}
		if string(got) != tt.want {
			t.Fatalf("chunk %d = %s, want %s", i, got, tt.want)
		}
	}
}
