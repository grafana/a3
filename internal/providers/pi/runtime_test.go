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

func TestPiRPCTransportGetsStructuredCommands(t *testing.T) {
	t.Parallel()

	stdin := &recordingWriteCloser{}
	transport := newPiRPCTransport(stdin, func(Event) {}, func(string) error { return nil }, func(error) {})
	result := make(chan []Command, 1)
	errResult := make(chan error, 1)
	go func() {
		commands, err := transport.GetCommands(context.Background())
		result <- commands
		errResult <- err
	}()
	waitForRuntimeInput(t, stdin, `"type":"get_commands"`)
	lines := decodeJSONLines(t, stdin.String())
	id, _ := lines[0]["id"].(string)
	transport.HandleLine(`{"id":"` + id + `","type":"response","command":"get_commands","success":true,"data":{"commands":[{"name":"skill:review","description":"Review code","source":"skill","location":"project","path":"/workspace/.pi/skills/review/SKILL.md"},{"name":"help","source":"extension"}]}}`)
	if err := <-errResult; err != nil {
		t.Fatal(err)
	}
	want := []Command{
		{Name: "skill:review", Description: "Review code", Source: "skill", Location: "project", Path: "/workspace/.pi/skills/review/SKILL.md"},
		{Name: "help", Source: "extension"},
	}
	if got := <-result; !reflect.DeepEqual(got, want) {
		t.Fatalf("commands = %#v, want %#v", got, want)
	}
}

func TestPiRPCTransportInterleavesCommandsAndUIInteraction(t *testing.T) {
	t.Parallel()

	stdin := &recordingWriteCloser{}
	var interaction Interaction
	transport := NewRuntime(stdin, RuntimeCallbacks{
		Interaction: func(event Interaction) { interaction = event },
	})
	type result struct {
		commands []Command
		err      error
	}
	commandResult := make(chan result, 1)
	go func() {
		commands, err := transport.GetCommands(context.Background())
		commandResult <- result{commands: commands, err: err}
	}()
	waitForRuntimeInput(t, stdin, `"type":"get_commands"`)
	getCommandsID, _ := decodeJSONLines(t, stdin.String())[0]["id"].(string)

	transport.HandleLine(`{"type":"extension_ui_request","id":"dialog-1","method":"confirm","title":"Continue?","message":"Load skills?"}`)
	if interaction.ID != "dialog-1" || interaction.Kind != "permission" {
		t.Fatalf("interaction = %#v", interaction)
	}
	select {
	case got := <-commandResult:
		t.Fatalf("GetCommands settled before its response: %#v", got)
	default:
	}
	if err := interaction.Respond(context.Background(), Response{ChoiceIDs: []string{"yes"}}); err != nil {
		t.Fatal(err)
	}

	lines := decodeJSONLines(t, stdin.String())
	wantUIResponse := map[string]any{
		"type":      "extension_ui_response",
		"id":        "dialog-1",
		"confirmed": true,
	}
	if len(lines) != 2 || !reflect.DeepEqual(lines[1], wantUIResponse) {
		t.Fatalf("commands after UI reply = %#v, want second command %#v", lines, wantUIResponse)
	}

	transport.HandleLine(`{"id":"` + getCommandsID + `","type":"response","command":"get_commands","success":true,"data":{"commands":[{"name":"skill:review","source":"skill"}]}}`)
	select {
	case got := <-commandResult:
		if got.err != nil {
			t.Fatal(got.err)
		}
		want := []Command{{Name: "skill:review", Source: "skill"}}
		if !reflect.DeepEqual(got.commands, want) {
			t.Fatalf("commands = %#v, want %#v", got.commands, want)
		}
	case <-time.After(time.Second):
		t.Fatal("GetCommands remained blocked after its response")
	}
}

func TestPiRPCTransportFailsPendingCommandsOnEOF(t *testing.T) {
	t.Parallel()

	stdin := &recordingWriteCloser{}
	transport := newPiRPCTransport(stdin, func(Event) {}, func(string) error { return nil }, func(error) {})
	errResult := make(chan error, 1)
	go func() {
		_, err := transport.GetCommands(context.Background())
		errResult <- err
	}()
	waitForRuntimeInput(t, stdin, `"type":"get_commands"`)

	transport.End(io.ErrUnexpectedEOF)
	select {
	case err := <-errResult:
		if !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("error = %v, want io.ErrUnexpectedEOF", err)
		}
	case <-time.After(time.Second):
		t.Fatal("GetCommands remained blocked after RPC EOF")
	}
}

func TestPiRPCTransportCommandRequestHandlesMalformedUnsupportedAndCanceled(t *testing.T) {
	t.Parallel()

	t.Run("malformed", func(t *testing.T) {
		stdin := &recordingWriteCloser{}
		transport := newPiRPCTransport(stdin, func(Event) {}, func(string) error { return nil }, func(error) {})
		errResult := make(chan error, 1)
		go func() {
			_, err := transport.GetCommands(context.Background())
			errResult <- err
		}()
		waitForRuntimeInput(t, stdin, `"type":"get_commands"`)
		id, _ := decodeJSONLines(t, stdin.String())[0]["id"].(string)
		transport.HandleLine(`{"id":"` + id + `","type":"response","command":"get_commands","success":true,"data":{}}`)
		if err := <-errResult; err == nil || !strings.Contains(err.Error(), "commands") {
			t.Fatalf("error = %v, want malformed commands response", err)
		}
	})

	t.Run("unsupported", func(t *testing.T) {
		stdin := &recordingWriteCloser{}
		transport := newPiRPCTransport(stdin, func(Event) {}, func(string) error { return nil }, func(error) {})
		errResult := make(chan error, 1)
		go func() {
			_, err := transport.GetCommands(context.Background())
			errResult <- err
		}()
		waitForRuntimeInput(t, stdin, `"type":"get_commands"`)
		id, _ := decodeJSONLines(t, stdin.String())[0]["id"].(string)
		transport.HandleLine(`{"id":"` + id + `","type":"response","command":"get_commands","success":false,"error":"unknown command"}`)
		if err := <-errResult; !errors.Is(err, ErrGetCommandsUnsupported) {
			t.Fatalf("error = %v, want ErrGetCommandsUnsupported", err)
		}
	})

	t.Run("canceled", func(t *testing.T) {
		stdin := &recordingWriteCloser{}
		transport := newPiRPCTransport(stdin, func(Event) {}, func(string) error { return nil }, func(error) {})
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := transport.GetCommands(ctx)
		if !errors.Is(err, context.Canceled) || stdin.String() != "" {
			t.Fatalf("GetCommands error/input = %v %q", err, stdin.String())
		}
	})
}

func waitForRuntimeInput(t *testing.T, stdin *recordingWriteCloser, fragment string) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(stdin.String(), fragment) {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("timed out waiting for %q in %q", fragment, stdin.String())
}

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

func TestPiRPCTransportLeavesFireAndForgetUIRequestsUnanswered(t *testing.T) {
	t.Parallel()

	stdin := &recordingWriteCloser{}
	transport := newPiRPCTransport(stdin, func(Event) {}, func(string) error { return nil }, func(error) {})
	transport.HandleLine(`{"type":"extension_ui_request","id":"status-1","method":"setStatus"}`)

	lines := decodeJSONLines(t, stdin.String())
	if len(lines) != 0 {
		t.Fatalf("commands = %#v, want no response", lines)
	}
}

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
