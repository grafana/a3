// Test overview:
//
// System under test: Pi's JSONL RPC transport and its integration with a3 process lifecycle handling.
// These tests exercise prompt steering, settlement ordering, session capture, protocol failures, extension dialogs, and concurrent termination.
// The suite protects canonical one-shot and interactive Pi execution without requiring live model calls.

package pi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/grafana/a3/internal/providers"
)

type testEventType string

const (
	EventStdout testEventType = "stdout"
	EventStderr testEventType = "stderr"
)

type Event struct {
	Type testEventType
	Data string
}

func newPiRPCTransport(stdin io.WriteCloser, emit func(Event), updateConversation func(string) error, setError func(error)) *Runtime {
	return NewRuntime(stdin, RuntimeCallbacks{
		Text:         func(text string) { emit(Event{Type: EventStdout, Data: text}) },
		Continuation: updateConversation,
		Error:        setError,
		Stderr:       func(text string) { emit(Event{Type: EventStderr, Data: text}) },
	})
}

func (p *Runtime) finishInput() error { return p.FinishInput() }

func TestPiRPCTransportWaitsForSettlementBeforeClosing(t *testing.T) {
	t.Parallel()

	stdin := &recordingWriteCloser{}
	var events []Event
	var sessionID string
	var protocolErr error
	transport := newPiRPCTransport(
		stdin,
		func(event Event) { events = append(events, event) },
		func(id string) error { sessionID = id; return nil },
		func(err error) { protocolErr = err },
	)

	if err := transport.Send(context.Background(), "hello"); err != nil {
		t.Fatal(err)
	}
	assertJSONLine(t, stdin.String(), map[string]any{
		"type":              "prompt",
		"message":           "hello",
		"streamingBehavior": "steer",
	})
	promptID, _ := decodeJSONLines(t, stdin.String())[0]["id"].(string)
	if !strings.HasPrefix(promptID, "a3-rpc-") {
		t.Fatalf("prompt id = %q, want a3-rpc- prefix", promptID)
	}
	transport.HandleLine(`{"id":"` + promptID + `","type":"response","command":"prompt","success":true}`)

	if err := transport.finishInput(); err != nil {
		t.Fatal(err)
	}
	if stdin.Closed() {
		t.Fatal("stdin closed before agent_settled")
	}

	transport.HandleLine(`{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"world\nagain\n"}]}}`)
	transport.HandleLine("{\"type\":\"agent_settled\"}\r")
	lines := decodeJSONLines(t, stdin.String())
	if len(lines) != 2 || lines[1]["type"] != "get_state" {
		t.Fatalf("commands = %#v, want prompt then get_state", lines)
	}
	stateID, _ := lines[1]["id"].(string)
	if !strings.HasPrefix(stateID, "a3-rpc-") {
		t.Fatalf("state id = %q, want a3-rpc- prefix", stateID)
	}
	transport.HandleLine(`{"id":"` + stateID + `","type":"response","command":"get_state","success":true,"data":{"sessionId":"pi-session-1"}}`)

	if !stdin.Closed() {
		t.Fatal("stdin remains open after get_state response")
	}
	if sessionID != "pi-session-1" {
		t.Fatalf("sessionID = %q", sessionID)
	}
	if protocolErr != nil {
		t.Fatalf("protocolErr = %v", protocolErr)
	}
	if len(events) != 2 || events[0].Type != EventStdout || events[0].Data != "world" || events[1].Data != "again" {
		t.Fatalf("events = %#v", events)
	}
}

func TestPiRPCTransportDoesNotCloseForSettlementBeforePromptAcceptance(t *testing.T) {
	t.Parallel()

	stdin := &recordingWriteCloser{}
	transport := newPiRPCTransport(stdin, func(Event) {}, func(string) error { return nil }, func(error) {})
	if err := transport.Send(context.Background(), "first"); err != nil {
		t.Fatal(err)
	}
	commands := decodeJSONLines(t, stdin.String())
	firstID, _ := commands[0]["id"].(string)
	transport.HandleLine(`{"id":"` + firstID + `","type":"response","command":"prompt","success":true}`)
	transport.HandleLine(`{"type":"agent_settled"}`)

	if err := transport.Send(context.Background(), "second"); err != nil {
		t.Fatal(err)
	}
	transport.HandleLine(`{"type":"agent_settled"}`)
	if err := transport.finishInput(); err != nil {
		t.Fatal(err)
	}
	if got := decodeJSONLines(t, stdin.String()); len(got) != 2 {
		t.Fatalf("commands after stale settlement = %#v, want only two prompts", got)
	}
	if stdin.Closed() {
		t.Fatal("stdin closed before second prompt was accepted and settled")
	}

	commands = decodeJSONLines(t, stdin.String())
	secondID, _ := commands[1]["id"].(string)
	transport.HandleLine(`{"id":"` + secondID + `","type":"response","command":"prompt","success":true}`)
	commands = decodeJSONLines(t, stdin.String())
	if len(commands) != 3 || commands[2]["type"] != "get_state" {
		t.Fatalf("commands after prompt acceptance = %#v, want authoritative state request", commands)
	}
	stateID, _ := commands[2]["id"].(string)
	transport.HandleLine(`{"id":"` + stateID + `","type":"response","command":"get_state","success":true,"data":{"isStreaming":true}}`)
	if stdin.Closed() {
		t.Fatal("stdin closed when stale settlement was followed by busy state")
	}
	transport.HandleLine(`{"type":"agent_settled"}`)
	if got := decodeJSONLines(t, stdin.String()); len(got) != 4 || got[3]["type"] != "get_state" {
		t.Fatalf("commands after current settlement = %#v, want second state request", got)
	}
}

func TestPiRPCTransportRechecksBusyStateBeforeClosing(t *testing.T) {
	t.Parallel()

	stdin := &recordingWriteCloser{}
	transport := newPiRPCTransport(stdin, func(Event) {}, func(string) error { return nil }, func(error) {})
	if err := transport.Send(context.Background(), "hello"); err != nil {
		t.Fatal(err)
	}
	commands := decodeJSONLines(t, stdin.String())
	promptID, _ := commands[0]["id"].(string)
	transport.HandleLine(`{"id":"` + promptID + `","type":"response","command":"prompt","success":true}`)
	if err := transport.finishInput(); err != nil {
		t.Fatal(err)
	}
	transport.HandleLine(`{"type":"agent_settled"}`)
	commands = decodeJSONLines(t, stdin.String())
	stateID, _ := commands[1]["id"].(string)
	transport.HandleLine(`{"id":"` + stateID + `","type":"response","command":"get_state","success":true,"data":{"sessionId":"pi-session","isStreaming":true,"pendingMessageCount":1}}`)
	if stdin.Closed() {
		t.Fatal("stdin closed while Pi reported active work")
	}

	transport.HandleLine(`{"type":"agent_settled"}`)
	commands = decodeJSONLines(t, stdin.String())
	if len(commands) != 3 || commands[2]["type"] != "get_state" {
		t.Fatalf("commands = %#v, want a second state request", commands)
	}
}

func TestPiRPCTransportSendsMultiplePromptsAsSteering(t *testing.T) {
	t.Parallel()

	stdin := &recordingWriteCloser{}
	transport := newPiRPCTransport(stdin, func(Event) {}, func(string) error { return nil }, func(error) {})
	for _, text := range []string{"first", "change direction"} {
		if err := transport.Send(context.Background(), text); err != nil {
			t.Fatal(err)
		}
	}

	lines := decodeJSONLines(t, stdin.String())
	if len(lines) != 2 {
		t.Fatalf("commands = %#v", lines)
	}
	for i, line := range lines {
		want := map[string]any{"type": "prompt", "message": []string{"first", "change direction"}[i], "streamingBehavior": "steer"}
		delete(line, "id")
		if !reflect.DeepEqual(line, want) {
			t.Fatalf("command %d = %#v, want %#v", i, line, want)
		}
	}
}

func TestPiRPCTransportAbortsCurrentOperation(t *testing.T) {
	t.Parallel()

	stdin := &recordingWriteCloser{}
	transport := newPiRPCTransport(stdin, func(Event) {}, func(string) error { return nil }, func(error) {})
	if err := transport.Abort(context.Background()); err != nil {
		t.Fatal(err)
	}
	assertJSONLine(t, stdin.String(), map[string]any{"type": "abort"})
}

func TestPiRPCTransportAbortHonorsCanceledContext(t *testing.T) {
	t.Parallel()

	stdin := &recordingWriteCloser{}
	transport := newPiRPCTransport(stdin, func(Event) {}, func(string) error { return nil }, func(error) {})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := transport.Abort(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Abort error = %v, want context.Canceled", err)
	}
	if stdin.String() != "" {
		t.Fatalf("stdin = %q, want no abort command", stdin.String())
	}
}

func TestPiRPCTransportExpectedAbortRemainsUsable(t *testing.T) {
	t.Parallel()

	stdin := &recordingWriteCloser{}
	var gotErr error
	transport := newPiRPCTransport(stdin, func(Event) {}, func(string) error { return nil }, func(err error) { gotErr = err })
	if err := transport.Abort(context.Background()); err != nil {
		t.Fatal(err)
	}
	transport.HandleLine(`{"type":"message_end","message":{"role":"assistant","content":[],"stopReason":"aborted"}}`)
	if gotErr != nil {
		t.Fatalf("protocol error = %v, want expected abort ignored", gotErr)
	}
	if stdin.Closed() {
		t.Fatal("stdin closed after expected abort")
	}
	if err := transport.Send(context.Background(), "continue"); err != nil {
		t.Fatalf("Send after expected abort: %v", err)
	}
	lines := decodeJSONLines(t, stdin.String())
	if len(lines) != 2 || lines[0]["type"] != "abort" || lines[1]["type"] != "prompt" {
		t.Fatalf("commands = %#v, want abort then prompt", lines)
	}
}

func TestPiRPCTransportCompletedAbortDoesNotHideLaterFailure(t *testing.T) {
	t.Parallel()

	stdin := &recordingWriteCloser{}
	var gotErr error
	transport := newPiRPCTransport(stdin, func(Event) {}, func(string) error { return nil }, func(err error) { gotErr = err })
	if err := transport.Abort(context.Background()); err != nil {
		t.Fatal(err)
	}
	abortID, _ := decodeJSONLines(t, stdin.String())[0]["id"].(string)
	transport.HandleLine(`{"id":"` + abortID + `","type":"response","command":"abort","success":true}`)
	transport.HandleLine(`{"type":"message_end","message":{"role":"assistant","content":[],"stopReason":"aborted"}}`)
	if gotErr == nil || !strings.Contains(gotErr.Error(), "assistant generation aborted") {
		t.Fatalf("protocol error = %v, want unexpected abort failure", gotErr)
	}
	if !stdin.Closed() {
		t.Fatal("stdin remains open after unexpected abort")
	}
}

func TestPiRPCTransportCancelsDialogRequests(t *testing.T) {
	t.Parallel()

	stdin := &recordingWriteCloser{}
	transport := newPiRPCTransport(stdin, func(Event) {}, func(string) error { return nil }, func(error) {})
	transport.HandleLine(`{"type":"extension_ui_request","id":"dialog-1","method":"confirm","title":"Continue?"}`)
	transport.HandleLine(`{"type":"extension_ui_request","id":"status-1","method":"setStatus"}`)

	lines := decodeJSONLines(t, stdin.String())
	if len(lines) != 1 {
		t.Fatalf("commands = %#v, want one dialog response", lines)
	}
	want := map[string]any{"type": "extension_ui_response", "id": "dialog-1", "cancelled": true}
	if !reflect.DeepEqual(lines[0], want) {
		t.Fatalf("response = %#v, want %#v", lines[0], want)
	}
}

func TestPiRPCTransportRelaysSelectDialog(t *testing.T) {
	t.Parallel()

	stdin := &recordingWriteCloser{}
	var interaction providers.Interaction
	transport := NewRuntime(stdin, RuntimeCallbacks{
		Interaction: func(request providers.Interaction) providers.InteractionHandle {
			interaction = request
			return testInteractionHandle{}
		},
	})
	transport.HandleLine(`{"type":"extension_ui_request","id":"dialog-1","method":"select","title":"Allow command?","options":["Allow","Block"]}`)

	if interaction.Title != "Allow command?" || len(interaction.Questions) != 1 {
		t.Fatalf("interaction = %#v", interaction)
	}
	question := interaction.Questions[0]
	if question.Kind != providers.InteractionQuestionSelect || len(question.Options) != 2 || question.Options[1].Label != "Block" {
		t.Fatalf("question = %#v", question)
	}
	if err := interaction.Respond(context.Background(), providers.InteractionResponse{
		Decision: -1,
		Answers:  []providers.InteractionAnswer{{Question: 0, Options: []int{1}}},
	}); err != nil {
		t.Fatal(err)
	}

	lines := decodeJSONLines(t, stdin.String())
	want := map[string]any{"type": "extension_ui_response", "id": "dialog-1", "value": "Block"}
	if len(lines) != 1 || !reflect.DeepEqual(lines[0], want) {
		t.Fatalf("response = %#v, want %#v", lines, want)
	}
}

func TestPiRPCTransportSanitizesDialogDisplayWithoutChangingNativeOption(t *testing.T) {
	t.Parallel()

	malicious := "visible\u202e\x00\n" + strings.Repeat("x", 2*maxPiDisplayBytes)
	nativeOption := "native\u202e\x01" + strings.Repeat("y", 2*maxPiDisplayBytes)
	line, err := json.Marshal(map[string]any{
		"type":        "extension_ui_request",
		"id":          "dialog-private",
		"method":      "select",
		"title":       malicious,
		"placeholder": malicious,
		"options":     []string{nativeOption},
	})
	if err != nil {
		t.Fatal(err)
	}
	stdin := &recordingWriteCloser{}
	var interaction providers.Interaction
	transport := NewRuntime(stdin, RuntimeCallbacks{
		Interaction: func(request providers.Interaction) providers.InteractionHandle {
			interaction = request
			return testInteractionHandle{}
		},
	})
	transport.HandleLine(string(line))
	if len(interaction.Questions) != 1 || len(interaction.Questions[0].Options) != 1 {
		t.Fatalf("interaction = %#v", interaction)
	}
	for name, value := range map[string]string{
		"title": interaction.Title, "message": interaction.Message,
		"prompt": interaction.Questions[0].Prompt,
		"option": interaction.Questions[0].Options[0].Label,
	} {
		if len(value) > maxPiDisplayBytes {
			t.Errorf("%s bytes = %d, want at most %d", name, len(value), maxPiDisplayBytes)
		}
		if strings.ContainsAny(value, "\u202e\x00\x01\n\r\t") {
			t.Errorf("%s contains unsafe display characters: %q", name, value)
		}
	}
	if err := interaction.Respond(context.Background(), providers.InteractionResponse{
		Decision: -1,
		Answers:  []providers.InteractionAnswer{{Question: 0, Options: []int{0}}},
	}); err != nil {
		t.Fatal(err)
	}
	response := decodeJSONLines(t, stdin.String())
	if len(response) != 1 || response[0]["value"] != nativeOption {
		t.Fatalf("native response = %#v, want original option", response)
	}
}

func TestPiRPCTransportPrivatizesToolActivity(t *testing.T) {
	t.Parallel()

	stdin := &recordingWriteCloser{}
	var events []providers.StreamEvent
	transport := NewRuntime(stdin, RuntimeCallbacks{
		Stream: func(event providers.StreamEvent) { events = append(events, event) },
	})
	transport.HandleLine(`{"type":"tool_execution_start","toolCallId":"native-tool-id","toolName":"bash\n","args":{"command":"TOKEN=interaction-secret curl example.invalid","nested":{"private":"payload"}}}`)
	transport.HandleLine(`{"type":"tool_execution_end","toolCallId":"native-tool-id","toolName":"bash\n"}`)
	if len(events) != 2 || len(events[0].Activities) != 1 || len(events[1].Activities) != 1 {
		t.Fatalf("events = %#v, want matching activity start and end", events)
	}
	started := events[0].Activities[0]
	ended := events[1].Activities[0]
	if started.ID == "" || started.ID != ended.ID || strings.Contains(started.ID, "native-tool-id") {
		t.Fatalf("activity IDs = %q, %q, want matching synthetic IDs", started.ID, ended.ID)
	}
	for _, activity := range []providers.Activity{started, ended} {
		public := activity.ID + activity.Label + activity.Detail
		if strings.Contains(public, "interaction-secret") || strings.Contains(public, "payload") || strings.Contains(public, "native-tool-id") {
			t.Fatalf("native tool data escaped into activity: %#v", activity)
		}
		if activity.Label != "bash" || activity.Detail != "" {
			t.Fatalf("activity display = %#v, want sanitized tool name without raw args", activity)
		}
	}
}

func TestSafePiDisplaySanitizesPrefill(t *testing.T) {
	t.Parallel()

	value := "before\u202e\x02\r\nafter" + strings.Repeat("z", 2*maxPiDisplayBytes)
	got := safePiDisplay(value)
	if len(got) > maxPiDisplayBytes {
		t.Fatalf("display bytes = %d, want at most %d", len(got), maxPiDisplayBytes)
	}
	if strings.ContainsAny(got, "\u202e\x02\n\r\t") {
		t.Fatalf("display contains unsafe characters: %q", got)
	}
}

func TestPiRPCTransportCancelsDialogWithMalformedMessage(t *testing.T) {
	t.Parallel()

	stdin := &recordingWriteCloser{}
	registered := false
	transport := NewRuntime(stdin, RuntimeCallbacks{
		Interaction: func(providers.Interaction) providers.InteractionHandle {
			registered = true
			return testInteractionHandle{}
		},
	})
	transport.HandleLine(`{"type":"extension_ui_request","id":"dialog-1","method":"input","title":"Name","message":{"private":"payload"}}`)

	if registered {
		t.Fatal("malformed dialog was published")
	}
	want := map[string]any{"type": "extension_ui_response", "id": "dialog-1", "cancelled": true}
	if lines := decodeJSONLines(t, stdin.String()); len(lines) != 1 || !reflect.DeepEqual(lines[0], want) {
		t.Fatalf("responses = %#v, want %#v", lines, want)
	}
}

func TestPiRPCTransportFailsClosedWhenDialogResponseWriteFails(t *testing.T) {
	t.Parallel()

	wantErr := errors.New("write dialog response")
	stdin := &recordingWriteCloser{writeErr: wantErr}
	var interaction providers.Interaction
	var protocolErr error
	transport := NewRuntime(stdin, RuntimeCallbacks{
		Error: func(err error) { protocolErr = err },
		Interaction: func(request providers.Interaction) providers.InteractionHandle {
			interaction = request
			return testInteractionHandle{}
		},
	})
	transport.HandleLine(`{"type":"extension_ui_request","id":"dialog-1","method":"confirm","title":"Continue?"}`)

	err := interaction.Respond(context.Background(), providers.InteractionResponse{
		Decision: -1,
		Answers:  []providers.InteractionAnswer{{Question: 0, Values: []string{"true"}}},
	})
	if !errors.Is(err, wantErr) {
		t.Fatalf("Respond error = %v, want %v", err, wantErr)
	}
	if !errors.Is(protocolErr, wantErr) {
		t.Fatalf("protocol error = %v, want %v", protocolErr, wantErr)
	}
	if !stdin.Closed() {
		t.Fatal("stdin remains open after dialog response write failure")
	}
}

func TestPiRPCTransportCancelsBlockedDialogResponseWrite(t *testing.T) {
	t.Parallel()

	stdin := newContextBlockingWriteCloser()
	defer close(stdin.release)
	var interaction providers.Interaction
	var protocolErr error
	transport := NewRuntime(stdin, RuntimeCallbacks{
		Error: func(err error) { protocolErr = err },
		Interaction: func(request providers.Interaction) providers.InteractionHandle {
			interaction = request
			return testInteractionHandle{}
		},
	})
	transport.HandleLine(`{"type":"extension_ui_request","id":"dialog-1","method":"confirm","title":"Continue?"}`)
	ctx, cancel := context.WithCancel(context.Background())
	responseDone := make(chan error, 1)
	go func() {
		responseDone <- interaction.Respond(ctx, providers.InteractionResponse{
			Decision: -1,
			Answers:  []providers.InteractionAnswer{{Question: 0, Values: []string{"true"}}},
		})
	}()
	select {
	case <-stdin.blocked:
	case <-time.After(time.Second):
		t.Fatal("dialog response write did not block")
	}
	cancel()
	select {
	case err := <-responseDone:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Respond error = %v, want context.Canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("context cancellation did not unblock dialog response write")
	}
	if !stdin.Closed() {
		t.Fatal("stdin remains open after canceled dialog response write")
	}
	if protocolErr != nil {
		t.Fatalf("context cancellation reported a protocol failure: %v", protocolErr)
	}
}

func TestPiRPCTransportMapsDialogAnswers(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		request    string
		wantKind   providers.InteractionQuestionKind
		answer     providers.InteractionAnswer
		wantResult map[string]any
	}{
		{
			name:     "negative confirmation",
			request:  `{"type":"extension_ui_request","id":"confirm-1","method":"confirm","title":"Continue?","message":"Run it?"}`,
			wantKind: providers.InteractionQuestionConfirm,
			answer:   providers.InteractionAnswer{Question: 0, Values: []string{"false"}},
			wantResult: map[string]any{
				"type": "extension_ui_response", "id": "confirm-1", "confirmed": false,
			},
		},
		{
			name:     "input",
			request:  `{"type":"extension_ui_request","id":"input-1","method":"input","title":"Name","placeholder":"type a name"}`,
			wantKind: providers.InteractionQuestionText,
			answer:   providers.InteractionAnswer{Question: 0, Values: []string{"Ada"}},
			wantResult: map[string]any{
				"type": "extension_ui_response", "id": "input-1", "value": "Ada",
			},
		},
		{
			name:     "editor",
			request:  `{"type":"extension_ui_request","id":"editor-1","method":"editor","title":"Edit","prefill":"before"}`,
			wantKind: providers.InteractionQuestionEditor,
			answer:   providers.InteractionAnswer{Question: 0, Values: []string{"after"}},
			wantResult: map[string]any{
				"type": "extension_ui_response", "id": "editor-1", "value": "after",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			stdin := &recordingWriteCloser{}
			var interaction providers.Interaction
			transport := NewRuntime(stdin, RuntimeCallbacks{
				Interaction: func(request providers.Interaction) providers.InteractionHandle {
					interaction = request
					return testInteractionHandle{}
				},
			})
			transport.HandleLine(tt.request)
			if len(interaction.Questions) != 1 || interaction.Questions[0].Kind != tt.wantKind {
				t.Fatalf("interaction = %#v", interaction)
			}
			if err := interaction.Respond(context.Background(), providers.InteractionResponse{
				Decision: -1,
				Answers:  []providers.InteractionAnswer{tt.answer},
			}); err != nil {
				t.Fatal(err)
			}
			lines := decodeJSONLines(t, stdin.String())
			if len(lines) != 1 || !reflect.DeepEqual(lines[0], tt.wantResult) {
				t.Fatalf("response = %#v, want %#v", lines, tt.wantResult)
			}
		})
	}
}

type testInteractionHandle struct{}

func (testInteractionHandle) Resolve()   {}
func (testInteractionHandle) Cancel()    {}
func (testInteractionHandle) Fail(error) {}

func TestPiRPCTransportSurfacesAssistantFailure(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		line string
		want string
	}{
		{
			name: "error",
			line: `{"type":"message_end","message":{"role":"assistant","content":[],"stopReason":"error","errorMessage":"authentication failed"}}`,
			want: "authentication failed",
		},
		{
			name: "aborted",
			line: `{"type":"message_end","message":{"role":"assistant","content":[],"stopReason":"aborted"}}`,
			want: "assistant generation aborted",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			stdin := &recordingWriteCloser{}
			var gotErr error
			transport := newPiRPCTransport(stdin, func(Event) {}, func(string) error { return nil }, func(err error) { gotErr = err })
			transport.HandleLine(tt.line)
			if gotErr == nil || !strings.Contains(gotErr.Error(), tt.want) {
				t.Fatalf("error = %v, want %q", gotErr, tt.want)
			}
			if !stdin.Closed() {
				t.Fatal("stdin remains open after assistant failure")
			}
		})
	}
}

func TestPiRPCTransportReadsLargeJSONLRecord(t *testing.T) {
	t.Parallel()

	stdin := &recordingWriteCloser{}
	var events []Event
	var protocolErr error
	transport := newPiRPCTransport(stdin, func(event Event) { events = append(events, event) }, func(string) error { return nil }, func(err error) { protocolErr = err })
	text := strings.Repeat("x", 2*1024*1024)
	line, err := json.Marshal(map[string]any{
		"type": "message_end",
		"message": map[string]any{
			"role":    "assistant",
			"content": []map[string]any{{"type": "text", "text": text}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	transport.Read(strings.NewReader(string(line) + "\n"))
	if protocolErr != nil {
		t.Fatalf("protocolErr = %v", protocolErr)
	}
	if len(events) != 1 || events[0].Data != text {
		t.Fatalf("events = %d, want one complete large text event", len(events))
	}
}

func TestPiRPCTransportSurfacesProtocolFailures(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		line string
		want string
	}{
		{name: "malformed JSON", line: `{not-json`, want: "decode pi rpc line"},
		{name: "rejected command", line: `{"type":"response","command":"prompt","success":false,"error":"model unavailable"}`, want: "pi rpc prompt: model unavailable"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			stdin := &recordingWriteCloser{}
			var events []Event
			var gotErr error
			transport := newPiRPCTransport(stdin, func(event Event) { events = append(events, event) }, func(string) error { return nil }, func(err error) { gotErr = err })
			transport.HandleLine(tt.line)
			if gotErr == nil || !strings.Contains(gotErr.Error(), tt.want) {
				t.Fatalf("error = %v, want containing %q", gotErr, tt.want)
			}
			if !stdin.Closed() {
				t.Fatal("stdin remains open after protocol failure")
			}
			if len(events) != 1 || events[0].Type != EventStderr || !strings.Contains(events[0].Data, tt.want) {
				t.Fatalf("events = %#v", events)
			}
		})
	}
}

func TestPiRPCTransportRecordsStateRequestWriteFailure(t *testing.T) {
	t.Parallel()

	wantErr := errors.New("write state request")
	stdin := &recordingWriteCloser{writeErr: wantErr}
	var gotErr error
	transport := newPiRPCTransport(stdin, func(Event) {}, func(string) error { return nil }, func(err error) { gotErr = err })
	err := transport.finishInput()
	if !errors.Is(err, wantErr) {
		t.Fatalf("finishInput error = %v, want %v", err, wantErr)
	}
	if !errors.Is(gotErr, wantErr) {
		t.Fatalf("protocol error = %v, want %v", gotErr, wantErr)
	}
	if !stdin.Closed() {
		t.Fatal("stdin remains open after state request write failure")
	}
}

func TestPiRPCTransportWaitsForFirstFailureToBeRecorded(t *testing.T) {
	t.Parallel()

	stdin := &recordingWriteCloser{}
	recordingStarted := make(chan struct{})
	releaseRecording := make(chan struct{})
	firstDone := make(chan struct{})
	transport := newPiRPCTransport(stdin, func(Event) {}, func(string) error { return nil }, func(error) {
		close(recordingStarted)
		<-releaseRecording
	})
	go func() {
		transport.fail(errors.New("first failure"))
		close(firstDone)
	}()
	<-recordingStarted

	duplicateStarted := make(chan struct{})
	duplicateDone := make(chan struct{})
	go func() {
		close(duplicateStarted)
		transport.fail(errors.New("duplicate failure"))
		close(duplicateDone)
	}()
	<-duplicateStarted
	select {
	case <-duplicateDone:
		t.Fatal("duplicate failure returned before first failure was recorded")
	case <-time.After(50 * time.Millisecond):
	}

	close(releaseRecording)
	<-firstDone
	<-duplicateDone
}

func TestPiRPCTransportPreservesConversationUpdateErrors(t *testing.T) {
	t.Parallel()

	stdin := &recordingWriteCloser{}
	wantErr := errors.New("update conversation")
	var gotErr error
	transport := newPiRPCTransport(stdin, func(Event) {}, func(string) error { return wantErr }, func(err error) { gotErr = err })
	if err := transport.finishInput(); err != nil {
		t.Fatal(err)
	}
	lines := decodeJSONLines(t, stdin.String())
	stateID, _ := lines[0]["id"].(string)
	transport.HandleLine(`{"id":"` + stateID + `","type":"response","command":"get_state","success":true,"data":{"sessionId":"pi-session-1"}}`)
	if !errors.Is(gotErr, wantErr) {
		t.Fatalf("error = %v, want %v", gotErr, wantErr)
	}
}

type recordingWriteCloser struct {
	mu       sync.Mutex
	buf      bytes.Buffer
	closed   bool
	writeErr error
	closeErr error
}

type contextBlockingWriteCloser struct {
	blocked   chan struct{}
	closed    chan struct{}
	release   chan struct{}
	blockOnce sync.Once
	closeOnce sync.Once
}

func newContextBlockingWriteCloser() *contextBlockingWriteCloser {
	return &contextBlockingWriteCloser{
		blocked: make(chan struct{}), closed: make(chan struct{}), release: make(chan struct{}),
	}
}

func (w *contextBlockingWriteCloser) Write([]byte) (int, error) {
	w.blockOnce.Do(func() { close(w.blocked) })
	select {
	case <-w.closed:
		return 0, io.ErrClosedPipe
	case <-w.release:
		return 0, nil
	}
}

func (w *contextBlockingWriteCloser) Close() error {
	w.closeOnce.Do(func() { close(w.closed) })
	return nil
}

func (w *contextBlockingWriteCloser) Closed() bool {
	select {
	case <-w.closed:
		return true
	default:
		return false
	}
}

func (w *recordingWriteCloser) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return 0, errors.New("write after close")
	}
	if w.writeErr != nil {
		return 0, w.writeErr
	}
	return w.buf.Write(p)
}

func (w *recordingWriteCloser) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.closed = true
	return w.closeErr
}

func (w *recordingWriteCloser) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

func (w *recordingWriteCloser) Closed() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.closed
}

func assertJSONLine(t *testing.T, got string, want map[string]any) {
	t.Helper()
	lines := decodeJSONLines(t, got)
	if len(lines) != 1 {
		t.Fatalf("commands = %#v, want one", lines)
	}
	delete(lines[0], "id")
	if !reflect.DeepEqual(lines[0], want) {
		t.Fatalf("command = %#v, want %#v", lines[0], want)
	}
}

func decodeJSONLines(t *testing.T, text string) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(text), "\n") {
		if line == "" {
			continue
		}
		var value map[string]any
		if err := json.Unmarshal([]byte(line), &value); err != nil {
			t.Fatalf("decode %q: %v", line, err)
		}
		lines = append(lines, value)
	}
	return lines
}
