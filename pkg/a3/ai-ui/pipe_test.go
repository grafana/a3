// Test overview:
//
// System under test: the public durable projection API. These tests exercise
// opaque provider-neutral chunks independently of process ownership.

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

	"github.com/grafana/a3/pkg/a3"
)

func TestPipeStreamProjectsTextAndReconcilesActivity(t *testing.T) {
	t.Parallel()

	when := time.Date(2026, time.August, 2, 21, 30, 0, 0, time.UTC)
	result := a3.Result{ID: "process-1", Message: "hi 世界"}
	chunks := chunkStream(
		Event(a3.TextEvent{ID: "assistant", Delta: "hi "}),
		Event(a3.ActivityEvent{
			ID:         "command-1",
			Kind:       a3.ActivityKindCommand,
			Status:     a3.ActivityStatusRunning,
			Label:      "go test ./...",
			Detail:     "running tests",
			TextOffset: 3,
			Time:       when,
		}),
		Event(a3.TextEvent{ID: "assistant", Delta: "世界"}),
		Event(a3.ActivityEvent{
			ID:         "command-1",
			Kind:       a3.ActivityKindCommand,
			Status:     a3.ActivityStatusCompleted,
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

func TestPipeStreamProjectsAndReconcilesProcessLifecycle(t *testing.T) {
	t.Parallel()

	when := time.Date(2026, time.August, 4, 22, 0, 0, 0, time.UTC)
	result := a3.Result{ID: "a3-process-1", ExitCode: 0}
	response := httptest.NewRecorder()
	got, err := PipeStream(context.Background(), response, chunkStream(
		Event(a3.ProcessEvent{
			ID:       "a3-process-1",
			Provider: a3.ProviderCodex,
			State:    a3.ProcessStateQueued,
			Supports: a3.ProcessSupport{Interrupt: true},
			ExitCode: -1,
			Time:     when,
		}),
		Event(a3.ProcessEvent{
			ID:       "a3-process-1",
			Provider: a3.ProviderCodex,
			State:    a3.ProcessStateRunning,
			Supports: a3.ProcessSupport{Interrupt: true},
			PID:      43122,
			PGID:     43122,
			ExitCode: -1,
			Time:     when.Add(time.Second),
		}),
		Event(a3.ProcessEvent{
			ID:       "a3-process-1",
			Provider: a3.ProviderCodex,
			State:    a3.ProcessStateCompleted,
			Supports: a3.ProcessSupport{Interrupt: true},
			PID:      43122,
			PGID:     43122,
			ExitCode: 0,
			Time:     when.Add(2 * time.Second),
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
		`{"type":"data-process","id":"a3-process-1","data":{"state":"queued","provider":"codex","supports":{"interrupt":true,"input":false},"pid":0,"pgid":0,"exitCode":-1,"time":"2026-08-04T22:00:00Z"}}`,
		`{"type":"data-process","id":"a3-process-1","data":{"state":"running","provider":"codex","supports":{"interrupt":true,"input":false},"pid":43122,"pgid":43122,"exitCode":-1,"time":"2026-08-04T22:00:01Z"}}`,
		`{"type":"data-process","id":"a3-process-1","data":{"state":"completed","provider":"codex","supports":{"interrupt":true,"input":false},"pid":43122,"pgid":43122,"exitCode":0,"time":"2026-08-04T22:00:02Z"}}`,
		`{"type":"finish-step"}`,
		`{"type":"finish","finishReason":"stop"}`,
		`[DONE]`,
	}
	if got := sseData(response.Body.String()); !equalStrings(got, wantFrames) {
		t.Fatalf("frames = %#v, want %#v", got, wantFrames)
	}
}

func TestPipeStreamProjectsFailedAndStoppedProcessStatesBeforeTransportTerminal(t *testing.T) {
	t.Parallel()

	when := time.Date(2026, time.August, 4, 22, 0, 0, 0, time.UTC)
	tests := map[string]struct {
		state     a3.ProcessState
		exitCode  int
		finishErr error
		wantTail  []string
	}{
		"failed": {
			state:     a3.ProcessStateFailed,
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
			state:     a3.ProcessStateStopped,
			exitCode:  -1,
			finishErr: a3.ErrStopped,
			wantTail: []string{
				`{"type":"finish-step"}`,
				`{"type":"abort","reason":"process stopped"}`,
				`[DONE]`,
			},
		},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			response := httptest.NewRecorder()
			result := a3.Result{ID: "a3-process-1", ExitCode: test.exitCode}
			got, err := PipeStream(context.Background(), response, chunkStream(
				Event(a3.ProcessEvent{
					ID:       "a3-process-1",
					Provider: a3.ProviderCodex,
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
			wantProcess := `{"type":"data-process","id":"a3-process-1","data":{"state":"` + string(test.state) + `","provider":"codex","supports":{"interrupt":false,"input":false},"pid":43122,"pgid":43122,"exitCode":` + fmt.Sprint(test.exitCode) + `,"time":"2026-08-04T22:00:00Z"}}`
			if len(frames) < 3 || frames[2] != wantProcess {
				t.Fatalf("process frame = %#v, want %q", frames, wantProcess)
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
	result := a3.Result{ID: "process-1", Message: "ready"}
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
		"reserved activity": {Name: "activity", Value: "spoofed"},
		"reserved process":  {Name: "process", Value: "spoofed"},
		"invalid name":      {Name: "not valid", Value: "value"},
		"invalid JSON":      {Name: "lane-status", Value: func() {}},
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
	result := a3.Result{ID: "process-1", ExitCode: 7}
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

func TestPipeStreamRepresentsStoppedProcessAsAbort(t *testing.T) {
	t.Parallel()

	response := httptest.NewRecorder()
	result := a3.Result{ID: "process-1", ExitCode: -1}
	got, err := PipeStream(context.Background(), response, chunkStream(
		Finish(result, a3.ErrStopped),
	), ChatOptions{})
	if !errors.Is(err, a3.ErrStopped) {
		t.Fatalf("err = %v, want ErrStopped", err)
	}
	if !reflect.DeepEqual(got, result) {
		t.Fatalf("result = %#v, want %#v", got, result)
	}
	if !containsString(sseData(response.Body.String()), `{"type":"abort","reason":"process stopped"}`) {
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
		"nil event":          Event(nil),
		"process without ID": Event(a3.ProcessEvent{State: a3.ProcessStateQueued, ExitCode: -1}),
		"zero chunk":         {},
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
