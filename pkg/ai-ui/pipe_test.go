// Test overview:
//
// System under test: the public durable projection API. These tests exercise
// opaque provider-neutral chunks independently of conversation ownership.

package aiui

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/grafana/a3"
)

func TestPipeStreamProjectsTextAndReconcilesActivity(t *testing.T) {
	t.Parallel()

	when := time.Date(2026, time.August, 2, 21, 30, 0, 0, time.UTC)
	result := a3.Result{ID: "conversation-1", Message: "hi 世界"}
	chunks := chunkStream(
		Event(a3.TextEvent{ID: "assistant", Delta: "hi "}),
		Event(a3.ActivityEvent{
			ID:         "command-1",
			Kind:       a3.ActivityKindCommand,
			Status:     a3.StatusRunning,
			Label:      "go test ./...",
			Detail:     "running tests",
			TextOffset: 3,
			Time:       when,
		}),
		Event(a3.TextEvent{ID: "assistant", Delta: "世界"}),
		Event(a3.ActivityEvent{
			ID:         "command-1",
			Kind:       a3.ActivityKindCommand,
			Status:     a3.StatusCompleted,
			Label:      "go test ./...",
			Detail:     "tests passed",
			TextOffset: 3,
			Time:       when.Add(time.Second),
		}),
		Finish(result, nil),
	)
	response := httptest.NewRecorder()

	got, err := PipeStream(context.Background(), response, chunks, ChatOptions{
		MessageID:  "assistant-1",
		TextPartID: "text-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, result) {
		t.Fatalf("result = %#v, want %#v", got, result)
	}
	wantFrames := []string{
		`{"type":"start","messageId":"assistant-1"}`,
		`{"type":"start-step"}`,
		`{"type":"text-start","id":"text-1"}`,
		`{"type":"text-delta","id":"text-1","delta":"hi "}`,
		`{"type":"data-activity","id":"command-1","data":{"kind":"command","status":"running","label":"go test ./...","detail":"running tests","textOffset":3,"time":"2026-08-02T21:30:00Z"}}`,
		`{"type":"text-delta","id":"text-1","delta":"世界"}`,
		`{"type":"data-activity","id":"command-1","data":{"kind":"command","status":"completed","label":"go test ./...","detail":"tests passed","textOffset":3,"time":"2026-08-02T21:30:01Z"}}`,
		`{"type":"text-end","id":"text-1"}`,
		`{"type":"finish-step"}`,
		`{"type":"finish","finishReason":"stop"}`,
		`[DONE]`,
	}
	if got := sseData(response.Body.String()); !equalStrings(got, wantFrames) {
		t.Fatalf("frames = %#v, want %#v", got, wantFrames)
	}
}

func TestPipeStreamProjectsContinuation(t *testing.T) {
	t.Parallel()

	response := httptest.NewRecorder()
	result := a3.Result{Continuation: "thread-1"}
	got, err := PipeStream(context.Background(), response, chunkStream(
		Event(a3.ContinuationEvent{Continuation: "thread-1"}),
		Finish(result, nil),
	), ChatOptions{MessageID: "assistant-1"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, result) {
		t.Fatalf("result = %#v, want %#v", got, result)
	}
	want := []string{
		`{"type":"start","messageId":"assistant-1"}`,
		`{"type":"start-step"}`,
		`{"type":"data-continuation","data":{"continuation":"thread-1"}}`,
		`{"type":"finish-step"}`,
		`{"type":"finish","finishReason":"stop"}`,
		`[DONE]`,
	}
	if frames := sseData(response.Body.String()); !equalStrings(frames, want) {
		t.Fatalf("frames = %#v, want %#v", frames, want)
	}
}

func TestPipeStreamProjectsInteractionAsStableData(t *testing.T) {
	t.Parallel()

	when := time.Date(2026, time.August, 5, 19, 20, 0, 0, time.UTC)
	response := httptest.NewRecorder()
	_, err := PipeStream(context.Background(), response, chunkStream(
		Event(a3.InteractionEvent{
			ID:       "interaction-1",
			Provider: a3.Codex,
			Kind:     a3.InteractionKindPermission,
			State:    a3.InteractionStatePending,
			Title:    "Run command?",
			Message:  "The agent wants to run tests.",
			Decisions: []a3.InteractionDecision{{
				ID: "decision-1", Label: "Allow once", Description: "Run this command once",
				Effect: a3.InteractionDecisionAllow, Scope: a3.InteractionDecisionOnce,
			}},
			Questions: []a3.InteractionQuestion{{
				ID: "question-1", Prompt: "Environment", Kind: a3.InteractionQuestionSelect,
				Required: true,
				Options:  []a3.InteractionOption{{ID: "option-1", Label: "Staging", Description: "Use staging"}},
			}},
			Context:  a3.InteractionContext{Tool: "shell", Command: "go test ./...", Workdir: "/repo", Reason: "verify", Detail: "bounded"},
			Deadline: when.Add(time.Minute),
			Time:     when,
		}),
		Finish(a3.Result{}, nil),
	), ChatOptions{MessageID: "assistant-1"})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"type":"data-interaction","id":"interaction-1","data":{"provider":"codex","kind":"permission","state":"pending","title":"Run command?","message":"The agent wants to run tests.","decisions":[{"id":"decision-1","label":"Allow once","description":"Run this command once","effect":"allow","scope":"once"}],"questions":[{"id":"question-1","prompt":"Environment","kind":"select","required":true,"options":[{"id":"option-1","label":"Staging","description":"Use staging"}]}],"context":{"tool":"shell","command":"go test ./...","workdir":"/repo","reason":"verify","detail":"bounded"},"deadline":"2026-08-05T19:21:00Z","time":"2026-08-05T19:20:00Z"}}`
	if frames := sseData(response.Body.String()); !containsString(frames, want) {
		t.Fatalf("frames do not contain interaction:\n%#v", frames)
	}
}

func TestPipeStreamProjectsInteractionCapability(t *testing.T) {
	t.Parallel()

	response := httptest.NewRecorder()
	_, err := PipeStream(context.Background(), response, chunkStream(
		Event(a3.ConversationEvent{
			ID: "conversation-1", Provider: a3.Pi, State: a3.ConversationStateRunning,
			Capabilities: a3.Capabilities{Interactions: true}, ExitCode: -1,
		}),
		Finish(a3.Result{}, nil),
	), ChatOptions{MessageID: "assistant-1"})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"type":"data-conversation","id":"conversation-1","data":{"state":"running","provider":"pi","capabilities":{"interrupt":false,"followUp":false,"interactions":true},"pid":0,"pgid":0,"exitCode":-1,"time":"0001-01-01T00:00:00Z"}}`
	if frames := sseData(response.Body.String()); !containsString(frames, want) {
		t.Fatalf("frames do not contain interaction capability:\n%#v", frames)
	}
}

func TestPipeStreamProjectsChildThreadAndActivityAttribution(t *testing.T) {
	t.Parallel()

	response := httptest.NewRecorder()
	_, err := PipeStream(context.Background(), response, chunkStream(
		Event(a3.ThreadEvent{ID: "child-1", Status: a3.StatusRunning}),
		Event(a3.ActivityEvent{
			ID: "tool-1", ThreadID: "child-1", Kind: a3.ActivityKindTool,
			Status: a3.StatusRunning,
		}),
		Finish(a3.Result{}, nil),
	), ChatOptions{MessageID: "assistant-1"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		`{"type":"start","messageId":"assistant-1"}`,
		`{"type":"start-step"}`,
		`{"type":"data-thread","id":"child-1","data":{"parentId":"","status":"running"}}`,
		`{"type":"data-activity","id":"tool-1","data":{"threadId":"child-1","kind":"tool","status":"running","label":"","detail":"","textOffset":0,"time":"0001-01-01T00:00:00Z"}}`,
		`{"type":"finish-step"}`,
		`{"type":"finish","finishReason":"stop"}`,
		`[DONE]`,
	}
	if got := sseData(response.Body.String()); !equalStrings(got, want) {
		t.Fatalf("frames = %#v, want %#v", got, want)
	}
}

func TestPipeStreamProjectsAndReconcilesConversationLifecycle(t *testing.T) {
	t.Parallel()

	when := time.Date(2026, time.August, 4, 22, 0, 0, 0, time.UTC)
	result := a3.Result{ID: "a3-conversation-1", ExitCode: 0}
	response := httptest.NewRecorder()
	got, err := PipeStream(context.Background(), response, chunkStream(
		Event(a3.ConversationEvent{
			ID:           "a3-conversation-1",
			Provider:     a3.Codex,
			State:        a3.ConversationStateRunning,
			Capabilities: a3.Capabilities{Interrupt: true},
			PID:          43122,
			PGID:         43122,
			ExitCode:     -1,
			Time:         when.Add(time.Second),
		}),
		Event(a3.ConversationEvent{
			ID:           "a3-conversation-1",
			Provider:     a3.Codex,
			State:        a3.ConversationStateCompleted,
			Capabilities: a3.Capabilities{Interrupt: true},
			PID:          43122,
			PGID:         43122,
			ExitCode:     0,
			Time:         when.Add(2 * time.Second),
		}),
		Finish(result, nil),
	), ChatOptions{MessageID: "assistant-1"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, result) {
		t.Fatalf("result = %#v, want %#v", got, result)
	}

	wantFrames := []string{
		`{"type":"start","messageId":"assistant-1"}`,
		`{"type":"start-step"}`,
		`{"type":"data-conversation","id":"a3-conversation-1","data":{"state":"running","provider":"codex","capabilities":{"interrupt":true,"followUp":false,"interactions":false},"pid":43122,"pgid":43122,"exitCode":-1,"time":"2026-08-04T22:00:01Z"}}`,
		`{"type":"data-conversation","id":"a3-conversation-1","data":{"state":"completed","provider":"codex","capabilities":{"interrupt":true,"followUp":false,"interactions":false},"pid":43122,"pgid":43122,"exitCode":0,"time":"2026-08-04T22:00:02Z"}}`,
		`{"type":"finish-step"}`,
		`{"type":"finish","finishReason":"stop"}`,
		`[DONE]`,
	}
	if got := sseData(response.Body.String()); !equalStrings(got, wantFrames) {
		t.Fatalf("frames = %#v, want %#v", got, wantFrames)
	}
}

func TestPipeStreamProjectsFailedAndStoppedConversationStatesBeforeTransportTerminal(t *testing.T) {
	t.Parallel()

	when := time.Date(2026, time.August, 4, 22, 0, 0, 0, time.UTC)
	tests := map[string]struct {
		state     a3.ConversationState
		exitCode  int
		finishErr error
		wantTail  []string
	}{
		"failed": {
			state:     a3.ConversationStateFailed,
			exitCode:  7,
			finishErr: errors.New("provider failed"),
			wantTail: []string{
				`{"type":"finish-step"}`,
				`{"type":"error","errorText":"The agent could not complete the request."}`,
				`{"type":"finish","finishReason":"error"}`,
				`[DONE]`,
			},
		},
		"stopped": {
			state:     a3.ConversationStateStopped,
			exitCode:  -1,
			finishErr: a3.ErrStopped,
			wantTail: []string{
				`{"type":"finish-step"}`,
				`{"type":"abort","reason":"conversation stopped"}`,
				`[DONE]`,
			},
		},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			response := httptest.NewRecorder()
			result := a3.Result{ID: "a3-conversation-1", ExitCode: test.exitCode}
			got, err := PipeStream(context.Background(), response, chunkStream(
				Event(a3.ConversationEvent{
					ID:       "a3-conversation-1",
					Provider: a3.Codex,
					State:    test.state,
					PID:      43122,
					PGID:     43122,
					ExitCode: test.exitCode,
					Time:     when,
				}),
				Finish(result, test.finishErr),
			), ChatOptions{})
			if !errors.Is(err, test.finishErr) {
				t.Fatalf("err = %v, want %v", err, test.finishErr)
			}
			if !reflect.DeepEqual(got, result) {
				t.Fatalf("result = %#v, want %#v", got, result)
			}

			frames := sseData(response.Body.String())
			wantConversation := `{"type":"data-conversation","id":"a3-conversation-1","data":{"state":"` + string(test.state) + `","provider":"codex","capabilities":{"interrupt":false,"followUp":false,"interactions":false},"pid":43122,"pgid":43122,"exitCode":` + fmt.Sprint(test.exitCode) + `,"time":"2026-08-04T22:00:00Z"}}`
			if len(frames) < 3 || frames[2] != wantConversation {
				t.Fatalf("conversation frame = %#v, want %q", frames, wantConversation)
			}
			if !equalStrings(frames[3:], test.wantTail) {
				t.Fatalf("frame tail = %#v, want %#v", frames[3:], test.wantTail)
			}
		})
	}
}

func TestPipeStreamProjectsNamedDataAndFinishMetadata(t *testing.T) {
	t.Parallel()

	response := httptest.NewRecorder()
	result := a3.Result{ID: "conversation-1", Message: "ready"}
	got, err := PipeStream(context.Background(), response, chunkStream(
		NamedData(Data{
			Name:  "lane-status",
			ID:    "lane-1",
			Value: map[string]any{"phase": "queued"},
		}),
		Event(a3.TextEvent{Delta: "ready"}),
		Finish(result, nil),
	), ChatOptions{
		MessageID:       "assistant-1",
		TextPartID:      "text-1",
		MessageMetadata: map[string]any{"state": "partial"},
		FinishMetadata:  map[string]any{"state": "settled"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, result) {
		t.Fatalf("result = %#v, want %#v", got, result)
	}
	wantFrames := []string{
		`{"type":"start","messageId":"assistant-1","messageMetadata":{"state":"partial"}}`,
		`{"type":"start-step"}`,
		`{"type":"data-lane-status","id":"lane-1","data":{"phase":"queued"}}`,
		`{"type":"text-start","id":"text-1"}`,
		`{"type":"text-delta","id":"text-1","delta":"ready"}`,
		`{"type":"text-end","id":"text-1"}`,
		`{"type":"finish-step"}`,
		`{"type":"finish","finishReason":"stop","messageMetadata":{"state":"settled"}}`,
		`[DONE]`,
	}
	if got := sseData(response.Body.String()); !equalStrings(got, wantFrames) {
		t.Fatalf("frames = %#v, want %#v", got, wantFrames)
	}
}

func TestPipeStreamRejectsInvalidNamedDataWithoutLeakingDetails(t *testing.T) {
	t.Parallel()

	for name, data := range map[string]Data{
		"reserved activity":     {Name: "activity", Value: "spoofed"},
		"reserved continuation": {Name: "continuation", Value: "spoofed"},
		"reserved conversation": {Name: "conversation", Value: "spoofed"},
		"reserved interaction":  {Name: "interaction", Value: "spoofed"},
		"invalid name":          {Name: "not valid", Value: "value"},
		"invalid JSON":          {Name: "lane-status", Value: func() {}},
	} {
		t.Run(name, func(t *testing.T) {
			response := httptest.NewRecorder()
			_, err := PipeStream(context.Background(), response, chunkStream(NamedData(data)), ChatOptions{})
			if err == nil {
				t.Fatal("PipeStream error = nil")
			}
			if strings.Contains(response.Body.String(), "activity") || strings.Contains(response.Body.String(), "func") {
				t.Fatalf("response leaked projection error: %s", response.Body.String())
			}
			if !containsString(sseData(response.Body.String()), `{"type":"error","errorText":"The agent could not complete the request."}`) {
				t.Fatalf("response does not contain safe error: %s", response.Body.String())
			}
		})
	}
}

func TestPipeStreamKeepsBackendFailurePrivate(t *testing.T) {
	t.Parallel()

	backendErr := errors.New("provider token abc123 was rejected")
	response := httptest.NewRecorder()
	result := a3.Result{ID: "conversation-1", ExitCode: 7}
	got, err := PipeStream(context.Background(), response, chunkStream(
		Event(a3.TextEvent{Delta: "partial"}),
		Finish(result, backendErr),
	), ChatOptions{PublicError: "Agent unavailable"})
	if !errors.Is(err, backendErr) {
		t.Fatalf("err = %v, want backend error", err)
	}
	if !reflect.DeepEqual(got, result) {
		t.Fatalf("result = %#v, want %#v", got, result)
	}
	if strings.Contains(response.Body.String(), "abc123") {
		t.Fatalf("response leaked backend error: %s", response.Body.String())
	}
	if !containsString(sseData(response.Body.String()), `{"type":"error","errorText":"Agent unavailable"}`) {
		t.Fatalf("response does not contain public error: %s", response.Body.String())
	}
}

func TestPipeStreamRepresentsStoppedConversationAsAbort(t *testing.T) {
	t.Parallel()

	response := httptest.NewRecorder()
	result := a3.Result{ID: "conversation-1", ExitCode: -1}
	got, err := PipeStream(context.Background(), response, chunkStream(
		Finish(result, a3.ErrStopped),
	), ChatOptions{})
	if !errors.Is(err, a3.ErrStopped) {
		t.Fatalf("err = %v, want ErrStopped", err)
	}
	if !reflect.DeepEqual(got, result) {
		t.Fatalf("result = %#v, want %#v", got, result)
	}
	if !containsString(sseData(response.Body.String()), `{"type":"abort","reason":"conversation stopped"}`) {
		t.Fatalf("response does not contain abort: %s", response.Body.String())
	}
}

func TestPipeStreamRequiresTerminalChunk(t *testing.T) {
	t.Parallel()

	response := httptest.NewRecorder()
	_, err := PipeStream(context.Background(), response, chunkStream(
		Event(a3.TextEvent{Delta: "unfinished"}),
	), ChatOptions{})
	if err == nil || !strings.Contains(err.Error(), "closed without a terminal chunk") {
		t.Fatalf("err = %v, want missing terminal error", err)
	}
	if !containsString(sseData(response.Body.String()), `{"type":"error","errorText":"The agent could not complete the request."}`) {
		t.Fatalf("response does not contain safe error: %s", response.Body.String())
	}
}

func TestPipeStreamRejectsEmptyEventWithoutLeakingDetails(t *testing.T) {
	t.Parallel()

	for name, value := range map[string]Chunk{
		"nil event":               Event(nil),
		"conversation without ID": Event(a3.ConversationEvent{State: a3.ConversationStateRunning, ExitCode: -1}),
		"zero chunk":              {},
	} {
		t.Run(name, func(t *testing.T) {
			response := httptest.NewRecorder()
			_, err := PipeStream(context.Background(), response, chunkStream(value), ChatOptions{})
			if err == nil {
				t.Fatal("PipeStream error = nil")
			}
			if strings.Contains(response.Body.String(), "unsupported A3 stream event") {
				t.Fatalf("response leaked projection error: %s", response.Body.String())
			}
			if !containsString(sseData(response.Body.String()), `{"type":"error","errorText":"The agent could not complete the request."}`) {
				t.Fatalf("response does not contain safe error: %s", response.Body.String())
			}
		})
	}
}

func TestPipeStreamExplicitAbort(t *testing.T) {
	t.Parallel()

	response := httptest.NewRecorder()
	_, err := PipeStream(context.Background(), response, chunkStream(
		Abort("worker cancelled"),
	), ChatOptions{})
	if !errors.Is(err, ErrAborted) {
		t.Fatalf("err = %v, want ErrAborted", err)
	}
	if !containsString(sseData(response.Body.String()), `{"type":"abort","reason":"worker cancelled"}`) {
		t.Fatalf("response does not contain abort: %s", response.Body.String())
	}
}

func TestPipeStreamAbortsWhenHTTPContextEnds(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	response := httptest.NewRecorder()
	_, err := PipeStream(ctx, response, make(chan Chunk), ChatOptions{})
	if !errors.Is(err, ErrAborted) || !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want ErrAborted and context.Canceled", err)
	}
	if !containsString(sseData(response.Body.String()), `{"type":"abort","reason":"request cancelled"}`) {
		t.Fatalf("response does not contain abort: %s", response.Body.String())
	}
}

func TestPipeStreamCancellationWinsWhenSourceAlsoCloses(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	stream := make(chan Chunk)
	close(stream)
	response := httptest.NewRecorder()
	_, err := PipeStream(ctx, response, stream, ChatOptions{})
	if !errors.Is(err, ErrAborted) || !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want ErrAborted and context.Canceled", err)
	}
	if strings.Contains(err.Error(), "closed without a terminal chunk") {
		t.Fatalf("cancellation was misclassified as an incomplete source: %v", err)
	}
}

func chunkStream(chunks ...Chunk) <-chan Chunk {
	stream := make(chan Chunk, len(chunks))
	for _, chunk := range chunks {
		stream <- chunk
	}
	close(stream)
	return stream
}
