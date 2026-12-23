package claude

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"reflect"
	"sync"
	"testing"
)

func TestRuntimeInitializesThenSendsPrompt(t *testing.T) {
	stdin := &recordingWriteCloser{}
	runtime := NewRuntime(stdin, RuntimeConfig{Prompt: "hello"}, RuntimeCallbacks{})

	if err := runtime.Start(); err != nil {
		t.Fatal(err)
	}
	assertClaudeWrite(t, stdin.line(0), map[string]any{
		"type":       "control_request",
		"request_id": "a3-initialize",
		"request": map[string]any{
			"subtype": "initialize",
			"hooks":   nil,
		},
	})

	runtime.HandleLine(`{"type":"control_response","response":{"subtype":"success","request_id":"a3-initialize","response":{}}}`)
	assertClaudeWrite(t, stdin.line(1), map[string]any{
		"type":               "user",
		"session_id":         "",
		"message":            map[string]any{"role": "user", "content": "hello"},
		"parent_tool_use_id": nil,
	})
}

func TestRuntimeSendsInitialPromptWhenInputFinishesBeforeInitialization(t *testing.T) {
	stdin := &recordingWriteCloser{}
	errors := make(chan error, 1)
	runtime := NewRuntime(stdin, RuntimeConfig{Prompt: "hello"}, RuntimeCallbacks{
		Error: func(err error) { errors <- err },
	})

	if err := runtime.Start(); err != nil {
		t.Fatal(err)
	}
	if err := runtime.FinishInput(); err != nil {
		t.Fatal(err)
	}
	if stdin.closed() {
		t.Fatal("stdin closed before initialization and the initial turn")
	}

	runtime.HandleLine(`{"type":"control_response","response":{"subtype":"success","request_id":"a3-initialize","response":{}}}`)
	assertClaudeWrite(t, stdin.line(1), map[string]any{
		"type":               "user",
		"session_id":         "",
		"message":            map[string]any{"role": "user", "content": "hello"},
		"parent_tool_use_id": nil,
	})
	select {
	case err := <-errors:
		t.Fatalf("runtime error = %v", err)
	default:
	}
	if stdin.closed() {
		t.Fatal("stdin closed before the initial result")
	}

	runtime.HandleLine(`{"type":"result","subtype":"success","is_error":false}`)
	if !stdin.closed() {
		t.Fatal("stdin remains open after the initial result")
	}
}

func TestRuntimeQueuesInputUntilInitialization(t *testing.T) {
	stdin := &recordingWriteCloser{}
	runtime := NewRuntime(stdin, RuntimeConfig{Prompt: "first"}, RuntimeCallbacks{})

	if err := runtime.Start(); err != nil {
		t.Fatal(err)
	}
	if err := runtime.Send(context.Background(), "second"); err != nil {
		t.Fatalf("Send before initialization: %v", err)
	}
	runtime.HandleLine(`{"type":"control_response","response":{"subtype":"success","request_id":"a3-initialize","response":{}}}`)

	for index, want := range []string{"first", "second"} {
		var message struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		}
		if err := json.Unmarshal([]byte(stdin.line(index+1)), &message); err != nil {
			t.Fatalf("decode line %d: %v", index+1, err)
		}
		if message.Message.Content != want {
			t.Fatalf("line %d content = %q, want %q", index+1, message.Message.Content, want)
		}
	}
}

func TestRuntimeCompletesOnlyAfterEveryActiveMessageSettles(t *testing.T) {
	stdin := &recordingWriteCloser{}
	runtime := NewRuntime(stdin, RuntimeConfig{}, RuntimeCallbacks{})
	runtime.HandleLine(`{"type":"control_response","response":{"subtype":"success","request_id":"a3-initialize","response":{}}}`)
	for _, message := range []string{"first", "second"} {
		if err := runtime.Send(context.Background(), message); err != nil {
			t.Fatal(err)
		}
	}

	runtime.HandleLine(`{"type":"result","subtype":"success","is_error":false}`)
	if runtime.Completed() {
		t.Fatal("Completed = true with an active message")
	}
	runtime.HandleLine(`{"type":"result","subtype":"success","is_error":false}`)
	if !runtime.Completed() {
		t.Fatal("Completed = false after every message settled")
	}
}

func TestRuntimeMapsAndAnswersPermissionPrompt(t *testing.T) {
	stdin := &recordingWriteCloser{}
	interactions := make(chan Interaction, 1)
	runtime := NewRuntime(stdin, RuntimeConfig{}, RuntimeCallbacks{
		Interaction: func(interaction Interaction) { interactions <- interaction },
	})

	runtime.HandleLine(`{"type":"control_request","request_id":"permission-1","request":{"subtype":"can_use_tool","tool_name":"Bash","input":{"command":"rm temp"},"tool_use_id":"tool-1","agent_id":"child-1","title":"Run a command?","display_name":"Bash command","description":"The command changes files."}}`)
	interaction := <-interactions
	interaction.Respond = nil
	interaction.Canceled = nil
	want := Interaction{
		Feedback: true, ID: "permission-1", ThreadID: "child-1", Kind: "permission",
		Title: "Bash command", Prompt: "rm temp", Command: "rm temp",
		Choices: []Choice{
			{ID: "allow", Label: "Allow", PermissionEffect: "allow_once"},
			{ID: "deny", Label: "Deny", PermissionEffect: "deny_once"},
		},
	}
	if !reflect.DeepEqual(interaction, want) {
		t.Fatalf("interaction = %#v, want %#v", interaction, want)
	}

	got := <-interactionsForReply(t, runtime, `{"type":"control_request","request_id":"permission-2","request":{"subtype":"can_use_tool","tool_name":"Write","input":{"file_path":"secret"}}}`)
	if err := got.Respond(context.Background(), Response{ChoiceIDs: []string{"allow"}}); err != nil {
		t.Fatal(err)
	}
	assertClaudeWrite(t, stdin.line(0), map[string]any{
		"type": "control_response",
		"response": map[string]any{
			"subtype":    "success",
			"request_id": "permission-2",
			"response": map[string]any{
				"behavior":     "allow",
				"updatedInput": map[string]any{"file_path": "secret"},
			},
		},
	})
}

func TestRuntimeDoesNotClassifyCallerInputAsPermission(t *testing.T) {
	runtime := NewRuntime(&recordingWriteCloser{}, RuntimeConfig{}, RuntimeCallbacks{})
	interaction := <-interactionsForReply(t, runtime, `{"type":"control_request","request_id":"question-1","request":{"subtype":"can_use_tool","tool_name":"AskUserQuestion","input":{"questions":[]}}}`)
	if interaction.Kind == "permission" {
		t.Fatalf("AskUserQuestion kind = %q, want non-permission", interaction.Kind)
	}
	for _, choice := range interaction.Choices {
		if choice.PermissionEffect != "" {
			t.Fatalf("AskUserQuestion choice = %#v, want no permission effect", choice)
		}
	}
}

func TestRuntimeCancelsPermissionAndDefersInputCloseUntilResult(t *testing.T) {
	stdin := &recordingWriteCloser{}
	interactions := make(chan Interaction, 1)
	runtime := NewRuntime(stdin, RuntimeConfig{Prompt: "hello"}, RuntimeCallbacks{
		Interaction: func(interaction Interaction) { interactions <- interaction },
	})
	if err := runtime.Start(); err != nil {
		t.Fatal(err)
	}
	runtime.HandleLine(`{"type":"control_response","response":{"subtype":"success","request_id":"a3-initialize","response":{}}}`)
	if err := runtime.FinishInput(); err != nil {
		t.Fatal(err)
	}
	if stdin.closed() {
		t.Fatal("stdin closed before the active result")
	}

	runtime.HandleLine(`{"type":"control_request","request_id":"permission-1","request":{"subtype":"can_use_tool","tool_name":"Bash","input":{}}}`)
	interaction := <-interactions
	if err := interaction.Respond(context.Background(), Response{Cancel: true}); err != nil {
		t.Fatal(err)
	}
	assertClaudeWrite(t, stdin.line(2), map[string]any{
		"type": "control_response",
		"response": map[string]any{
			"subtype":    "success",
			"request_id": "permission-1",
			"response": map[string]any{
				"behavior":  "deny",
				"message":   "Cancelled by user",
				"interrupt": true,
			},
		},
	})

	runtime.HandleLine(`{"type":"result","subtype":"success","is_error":false}`)
	if !stdin.closed() {
		t.Fatal("stdin remains open after the active result")
	}
}

func TestRuntimeSignalsNativePermissionCancellation(t *testing.T) {
	stdin := &recordingWriteCloser{}
	runtime := NewRuntime(stdin, RuntimeConfig{}, RuntimeCallbacks{})
	interactions := interactionsForReply(t, runtime, `{"type":"control_request","request_id":"permission-2","request":{"subtype":"can_use_tool","tool_name":"Write","input":{}}}`)
	interaction := <-interactions
	if interaction.Canceled == nil {
		t.Fatal("Canceled = nil")
	}

	runtime.HandleLine(`{"type":"control_cancel_request","request_id":"permission-2"}`)
	select {
	case <-interaction.Canceled:
	default:
		t.Fatal("Canceled remains open after control_cancel_request")
	}
	if err := interaction.Respond(context.Background(), Response{ChoiceIDs: []string{"allow"}}); err == nil {
		t.Fatal("Respond succeeded after control_cancel_request")
	}
	if got := stdin.line(0); got != "" {
		t.Fatalf("unexpected provider write: %s", got)
	}
}

func interactionsForReply(t *testing.T, runtime *Runtime, line string) <-chan Interaction {
	t.Helper()
	interactions := make(chan Interaction, 1)
	runtime.callbacks.Interaction = func(interaction Interaction) { interactions <- interaction }
	runtime.HandleLine(line)
	return interactions
}

type recordingWriteCloser struct {
	mu       sync.Mutex
	buffer   bytes.Buffer
	isClosed bool
}

func (w *recordingWriteCloser) Write(data []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.isClosed {
		return 0, io.ErrClosedPipe
	}
	return w.buffer.Write(data)
}

func (w *recordingWriteCloser) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.isClosed = true
	return nil
}

func (w *recordingWriteCloser) line(index int) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	lines := bytes.Split(bytes.TrimSpace(w.buffer.Bytes()), []byte{'\n'})
	if index >= len(lines) {
		return ""
	}
	return string(lines[index])
}

func (w *recordingWriteCloser) closed() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.isClosed
}

func assertClaudeWrite(t *testing.T, line string, want map[string]any) {
	t.Helper()
	var got map[string]any
	if err := json.Unmarshal([]byte(line), &got); err != nil {
		t.Fatalf("decode %q: %v", line, err)
	}
	if want["type"] == "user" {
		id, ok := got["uuid"].(string)
		if !ok || len(id) != 36 {
			t.Fatalf("missing message UUID: %#v", got)
		}
		delete(got, "uuid")
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("write = %#v, want %#v", got, want)
	}
}
