package aiui

import (
	"context"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/grafana/a3"
)

func TestNativeEventsRemainProjectable(t *testing.T) {
	tests := []struct {
		name  string
		event a3.StreamEvent
	}{
		{"reasoning", a3.ReasoningEvent{}}, {"contextUsage", a3.ContextUsageEvent{}},
		{"compaction", a3.CompactionEvent{}}, {"notice", a3.NoticeEvent{}},
		{"extensionStatus", a3.ExtensionStatusEvent{}}, {"extensionWidget", a3.ExtensionWidgetEvent{}},
		{"editorText", a3.EditorTextEvent{}}, {"sessionOptions", a3.SessionOptionsEvent{}},
		{"sessionTree", a3.SessionTreeEvent{}}, {"replayGap", a3.ReplayGapEvent{DroppedEvents: 3}},
		{"goal", a3.GoalEvent{Goal: &a3.Goal{Objective: "finish", Status: "active"}}},
		{"sessionBusy", a3.SessionBusyEvent{Continuation: "busy"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			response := httptest.NewRecorder()
			_, err := PipeStream(context.Background(), response, chunkStream(Event(test.event), Finish(a3.Result{}, nil)), ChatOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(response.Body.String(), `"type":"data-a3.`+test.name+`"`) {
				t.Fatalf("missing %s event: %s", test.name, response.Body.String())
			}
			if _, err := newApplicationDataChunk(Data{Name: "a3." + test.name, Value: "spoof"}); err == nil {
				t.Fatal("core event name available to application data")
			}
			if _, err := newApplicationDataChunk(Data{Name: test.name, Value: "application-owned"}); err != nil {
				t.Fatalf("previously valid application name rejected: %v", err)
			}
		})
	}
}

func TestTextEndSeparatesAssistantParts(t *testing.T) {
	response := httptest.NewRecorder()
	_, err := PipeStream(context.Background(), response, chunkStream(
		Event(a3.TextEvent{Delta: "before"}), Event(a3.TextEndEvent{}), Event(a3.TextEvent{Delta: "after"}), Finish(a3.Result{}, nil),
	), ChatOptions{TextPartID: "text"})
	if err != nil {
		t.Fatal(err)
	}
	body := response.Body.String()
	if strings.Count(body, `"type":"text-end"`) != 2 || !strings.Contains(body, `"type":"text-start","id":"text-2"`) {
		t.Fatal(body)
	}
}

func TestChildTextDoesNotChangeRootAssistantPart(t *testing.T) {
	response := httptest.NewRecorder()
	_, err := PipeStream(context.Background(), response, chunkStream(
		Event(a3.TextEvent{ID: "root-message", Delta: "before"}),
		Event(a3.TextEvent{ID: "child-message", ThreadID: "child", Delta: "child-only"}),
		Event(a3.TextEndEvent{ID: "child-message", ThreadID: "child"}),
		Event(a3.TextEvent{ID: "root-message", Delta: "after"}),
		Finish(a3.Result{}, nil),
	), ChatOptions{MessageID: "assistant", TextPartID: "text"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		`{"type":"start","messageId":"assistant"}`,
		`{"type":"start-step"}`,
		`{"type":"text-start","id":"text"}`,
		`{"type":"text-delta","id":"text","delta":"before"}`,
		`{"type":"text-delta","id":"text","delta":"after"}`,
		`{"type":"text-end","id":"text"}`,
		`{"type":"finish-step"}`,
		`{"type":"finish","finishReason":"stop"}`,
		`[DONE]`,
	}
	if got := sseData(response.Body.String()); !equalStrings(got, want) {
		t.Fatalf("frames = %#v, want %#v", got, want)
	}
}

func TestStructuredQuestionsAndTaskMetadataAreProjected(t *testing.T) {
	response := httptest.NewRecorder()
	_, err := PipeStream(context.Background(), response, chunkStream(
		Event(a3.ActivityEvent{ID: "task", Steps: []a3.TaskStep{{Text: "check", Status: a3.TaskStatusPending}}}),
		Event(a3.InteractionEvent{ID: "question", Questions: []a3.InteractionQuestion{{ID: "secret", Secret: true}}, Response: &a3.InteractionResponse{Answers: map[string]a3.QuestionAnswer{"secret": {Text: "credential-secret"}}}}),
		Finish(a3.Result{}, nil)), ChatOptions{})
	if err != nil {
		t.Fatal(err)
	}
	body := response.Body.String()
	if !strings.Contains(body, `"steps"`) || !strings.Contains(body, `"questions"`) {
		t.Fatal(body)
	}
	if strings.Contains(body, "credential-secret") {
		t.Fatal("secret answer was projected")
	}
}

func TestApplicationNoticeAndLibraryNoticeShareStream(t *testing.T) {
	response := httptest.NewRecorder()
	_, err := PipeStream(context.Background(), response, chunkStream(
		NamedData(Data{Name: "notice", ID: "application-1", Value: map[string]string{"message": "application notice"}}),
		Event(a3.NoticeEvent{ID: "library-1", Level: "info", Message: "library notice"}),
		Finish(a3.Result{}, nil),
	), ChatOptions{MessageID: "namespace-test", InitialData: []Data{{Name: "a3.application", Value: "still application-owned"}}})
	if err != nil {
		t.Fatal(err)
	}
	fixture, err := os.ReadFile("testdata/namespaced-events.sse")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := response.Body.String(), string(fixture)+"\n"; got != want {
		t.Fatalf("body:\n%s\nwant:\n%s", got, want)
	}
}
