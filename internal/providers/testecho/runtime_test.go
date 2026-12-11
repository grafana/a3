package testecho

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"reflect"
	"sync"
	"testing"
)

func TestRuntimeMapsAndAnswersInteraction(t *testing.T) {
	stdin := &runtimeWriteCloser{}
	interactions := make(chan Interaction, 1)
	runtime := NewRuntime(stdin, RuntimeCallbacks{
		Interaction: func(interaction Interaction) { interactions <- interaction },
	})
	runtime.HandleLine(`{"type":"a3_interaction","id":"question-1","threadId":"child-1","kind":"permission","title":"Pick","prompt":"Choose one","choices":[{"id":"one","label":"One","description":"First","permissionEffect":"allow_once"}]}`)

	interaction := <-interactions
	respond := interaction.Respond
	interaction.Respond = nil
	want := Interaction{
		ID: "question-1", ThreadID: "child-1", Kind: "permission", Title: "Pick", Prompt: "Choose one",
		Choices: []Choice{{ID: "one", Label: "One", Description: "First", PermissionEffect: "allow_once"}},
	}
	if !reflect.DeepEqual(interaction, want) {
		t.Fatalf("interaction = %#v, want %#v", interaction, want)
	}
	if err := respond(context.Background(), Response{ChoiceIDs: []string{"one"}}); err != nil {
		t.Fatal(err)
	}
	assertTestEchoWrite(t, stdin.String(), map[string]any{
		"type": "a3_interaction_response", "id": "question-1",
		"choiceIds": []any{"one"}, "text": "", "cancel": false,
	})
}

func TestRuntimeDefersCloseForPendingInteraction(t *testing.T) {
	stdin := &runtimeWriteCloser{}
	interactions := make(chan Interaction, 1)
	runtime := NewRuntime(stdin, RuntimeCallbacks{
		Interaction: func(interaction Interaction) { interactions <- interaction },
	})
	runtime.HandleLine(`{"type":"a3_interaction","id":"secret-1","kind":"text","prompt":"Token","allowText":true,"secret":true}`)
	if err := runtime.FinishInput(); err != nil {
		t.Fatal(err)
	}
	if stdin.Closed() {
		t.Fatal("stdin closed while an interaction is pending")
	}
	interaction := <-interactions
	if err := interaction.Respond(context.Background(), Response{Text: "sensitive"}); err != nil {
		t.Fatal(err)
	}
	if !stdin.Closed() {
		t.Fatal("stdin remains open after the pending interaction settles")
	}
}

func TestRuntimeIgnoresAlreadyClosedStdinAfterReply(t *testing.T) {
	stdin := &runtimeWriteCloser{closeErr: os.ErrClosed}
	interactions := make(chan Interaction, 1)
	runtime := NewRuntime(stdin, RuntimeCallbacks{
		Interaction: func(interaction Interaction) { interactions <- interaction },
	})
	runtime.HandleLine(`{"type":"a3_interaction","id":"permission-1","kind":"permission"}`)
	if err := runtime.FinishInput(); err != nil {
		t.Fatal(err)
	}
	if err := (<-interactions).Respond(context.Background(), Response{ChoiceIDs: []string{"allow"}}); err != nil {
		t.Fatalf("respond after provider exit: %v", err)
	}
}

func TestParseRecognizesInteractionProtocol(t *testing.T) {
	event := Parse(`{"type":"a3_interaction","id":"question-1"}`)
	if !event.Recognized || len(event.Text) != 0 || len(event.Activities) != 0 || event.Err != nil {
		t.Fatalf("event = %#v, want recognized control record", event)
	}
}

type runtimeWriteCloser struct {
	mu       sync.Mutex
	buffer   bytes.Buffer
	isClosed bool
	closeErr error
}

func (w *runtimeWriteCloser) Write(data []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.isClosed {
		return 0, io.ErrClosedPipe
	}
	return w.buffer.Write(data)
}

func (w *runtimeWriteCloser) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.isClosed = true
	return w.closeErr
}

func (w *runtimeWriteCloser) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buffer.String()
}

func (w *runtimeWriteCloser) Closed() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.isClosed
}

func assertTestEchoWrite(t *testing.T, line string, want map[string]any) {
	t.Helper()
	var got map[string]any
	if err := json.Unmarshal([]byte(line), &got); err != nil {
		t.Fatalf("decode %q: %v", line, err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("write = %#v, want %#v", got, want)
	}
}
