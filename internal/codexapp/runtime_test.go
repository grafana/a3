// Test overview:
//
// System under test: the internal Codex app-server JSON-RPC runtime.
// These tests exercise initialization, thread and turn startup, resume policy, request rejection, event mapping, interruption, and terminal reconciliation.
// The suite protects protocol sequencing and provider-neutral callbacks without exposing wire types publicly.

package codexapp

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestRuntimeHandshakeStartsNewThreadAndTurn(t *testing.T) {
	t.Parallel()

	var stdin bytes.Buffer
	var conversations []string
	runtime := New(&stdin, Config{Prompt: "hello", Workdir: "/workspace", Model: "gpt-5.5", Sandbox: "read-only"}, Callbacks{
		Conversation: func(id string) error {
			conversations = append(conversations, id)
			return nil
		},
	})
	if err := runtime.Start(); err != nil {
		t.Fatal(err)
	}
	assertRPC(t, rpcLines(t, stdin.String())[0], "initialize", map[string]any{
		"clientInfo":   map[string]any{"name": "a3", "title": "a3", "version": "devel"},
		"capabilities": map[string]any{"experimentalApi": true},
	})

	runtime.HandleLine(`{"jsonrpc":"2.0","id":1,"result":{}}`)
	lines := rpcLines(t, stdin.String())
	if lines[1]["method"] != "initialized" {
		t.Fatalf("second message = %#v, want initialized notification", lines[1])
	}
	assertRPC(t, lines[2], "thread/start", map[string]any{
		"cwd":            "/workspace",
		"approvalPolicy": "never",
		"sandbox":        "read-only",
	})

	runtime.HandleLine(`{"jsonrpc":"2.0","id":2,"result":{"thread":{"id":"thread-1"}}}`)
	if !reflect.DeepEqual(conversations, []string{"thread-1"}) {
		t.Fatalf("conversations = %#v", conversations)
	}
	lines = rpcLines(t, stdin.String())
	assertRPC(t, lines[3], "turn/start", map[string]any{
		"threadId": "thread-1",
		"model":    "gpt-5.5",
		"input":    []any{map[string]any{"type": "text", "text": "hello"}},
	})
}

func TestRuntimeResumesConversation(t *testing.T) {
	t.Parallel()

	var stdin bytes.Buffer
	runtime := New(&stdin, Config{Prompt: "again", Workdir: "/workspace", Conversation: "thread-old", Sandbox: "danger-full-access"}, Callbacks{})
	if err := runtime.Start(); err != nil {
		t.Fatal(err)
	}
	runtime.HandleLine(`{"jsonrpc":"2.0","id":1,"result":{}}`)
	lines := rpcLines(t, stdin.String())
	assertRPC(t, lines[2], "thread/resume", map[string]any{
		"threadId":       "thread-old",
		"cwd":            "/workspace",
		"approvalPolicy": "never",
		"sandbox":        "danger-full-access",
	})
}

func TestRuntimeRejectsUnsupportedSandbox(t *testing.T) {
	t.Parallel()

	var stdin bytes.Buffer
	runtime := New(&stdin, Config{Sandbox: "host-filesystem"}, Callbacks{})
	err := runtime.Start()
	if err == nil || !strings.Contains(err.Error(), `unsupported codex sandbox "host-filesystem"`) {
		t.Fatalf("error = %v", err)
	}
	if stdin.Len() != 0 {
		t.Fatalf("stdin = %q, want no initialization request", stdin.String())
	}
}

func TestRuntimeRejectsUnsupportedServerRequests(t *testing.T) {
	t.Parallel()

	var stdin bytes.Buffer
	var gotErr error
	runtime := New(&stdin, Config{}, Callbacks{Error: func(err error) { gotErr = err }})
	runtime.HandleLine(`{"jsonrpc":"2.0","id":1,"method":"item/tool/requestUserInput","params":{}}`)
	if gotErr == nil || gotErr.Error() != `unsupported codex app-server request "item/tool/requestUserInput"` {
		t.Fatalf("error = %v", gotErr)
	}
	if !runtime.Completed() {
		t.Fatal("runtime did not complete after unsupported server request")
	}
	if stdin.Len() != 0 {
		t.Fatalf("stdin = %q, want no response or handshake messages", stdin.String())
	}
}

func TestRuntimeStreamsTextAndReconcilesActivities(t *testing.T) {
	t.Parallel()

	var stdin bytes.Buffer
	var texts []Text
	var activities []Activity
	var completion Completion
	runtime := New(&stdin, Config{}, Callbacks{
		Text:     func(event Text) { texts = append(texts, event) },
		Activity: func(event Activity) { activities = append(activities, event) },
		Complete: func(event Completion) { completion = event },
	})
	runtime.HandleLine(`{"method":"item/agentMessage/delta","params":{"itemId":"msg-1","delta":"hi"}}`)
	runtime.HandleLine(`{"method":"item/started","params":{"item":{"id":"cmd-1","type":"commandExecution","command":"go test ./...","cwd":"/workspace","status":"inProgress"}}}`)
	runtime.HandleLine(`{"method":"item/completed","params":{"item":{"id":"cmd-1","type":"commandExecution","command":"go test ./...","cwd":"/workspace","status":"completed"}}}`)
	runtime.HandleLine(`{"method":"item/started","params":{"item":{"id":"patch-1","type":"fileChange","changes":[{"path":"main.go","kind":"update","diff":"..."}],"status":"inProgress"}}}`)
	runtime.HandleLine(`{"method":"item/completed","params":{"item":{"id":"patch-1","type":"fileChange","changes":[{"path":"main.go","kind":"update","diff":"..."}],"status":"failed"}}}`)
	runtime.HandleLine(`{"method":"turn/completed","params":{"threadId":"thread-1","turn":{"id":"turn-1","status":"completed","items":[]}}}`)

	if !reflect.DeepEqual(texts, []Text{{ID: "msg-1", Delta: "hi"}}) {
		t.Fatalf("texts = %#v", texts)
	}
	want := []Activity{
		{ID: "cmd-1", Kind: "command", Status: "running", Label: "go test ./...", Detail: "/workspace"},
		{ID: "cmd-1", Kind: "command", Status: "completed", Label: "go test ./...", Detail: "/workspace"},
		{ID: "patch-1", Kind: "file-change", Status: "running", Label: "main.go"},
		{ID: "patch-1", Kind: "file-change", Status: "failed", Label: "main.go"},
	}
	if !reflect.DeepEqual(activities, want) {
		t.Fatalf("activities = %#v, want %#v", activities, want)
	}
	if completion.Status != "completed" || completion.Err != nil {
		t.Fatalf("completion = %#v", completion)
	}
}

func TestRuntimeInterruptsKnownTurn(t *testing.T) {
	t.Parallel()

	var stdin bytes.Buffer
	runtime := New(&stdin, Config{}, Callbacks{})
	runtime.threadID = "thread-1"
	runtime.turnID = "turn-1"
	if err := runtime.Interrupt(); err != nil {
		t.Fatal(err)
	}
	assertRPC(t, rpcLines(t, stdin.String())[0], "turn/interrupt", map[string]any{"threadId": "thread-1", "turnId": "turn-1"})
}

func TestRuntimeQueuesOneInterruptUntilTurnStarts(t *testing.T) {
	t.Parallel()

	var stdin bytes.Buffer
	runtime := New(&stdin, Config{}, Callbacks{})
	if err := runtime.Start(); err != nil {
		t.Fatal(err)
	}
	if err := runtime.Interrupt(); err != nil {
		t.Fatal(err)
	}
	if err := runtime.Interrupt(); err != nil {
		t.Fatal(err)
	}

	runtime.HandleLine(`{"jsonrpc":"2.0","id":1,"result":{}}`)
	runtime.HandleLine(`{"jsonrpc":"2.0","id":2,"result":{"thread":{"id":"thread-1"}}}`)
	if err := runtime.Interrupt(); err != nil {
		t.Fatal(err)
	}
	runtime.HandleLine(`{"jsonrpc":"2.0","id":3,"result":{"turn":{"id":"turn-1"}}}`)

	lines := rpcLines(t, stdin.String())
	var interrupts []map[string]any
	for _, line := range lines {
		if line["method"] == "turn/interrupt" {
			interrupts = append(interrupts, line)
		}
	}
	if len(interrupts) != 1 {
		t.Fatalf("interrupts = %#v, want one queued interrupt", interrupts)
	}
	assertRPC(t, interrupts[0], "turn/interrupt", map[string]any{"threadId": "thread-1", "turnId": "turn-1"})
}

func TestRuntimeCompletionClearsQueuedInterrupt(t *testing.T) {
	t.Parallel()

	var stdin bytes.Buffer
	runtime := New(&stdin, Config{}, Callbacks{})
	runtime.threadID = "thread-1"
	if err := runtime.Interrupt(); err != nil {
		t.Fatal(err)
	}
	runtime.complete("stopped", nil)
	runtime.HandleLine(`{"jsonrpc":"2.0","id":3,"result":{"turn":{"id":"turn-1"}}}`)

	if stdin.Len() != 0 {
		t.Fatalf("stdin = %q, want no interrupt after completion", stdin.String())
	}
}

func TestRuntimeCompletionCannotOvertakeInterruptWrite(t *testing.T) {
	t.Parallel()

	stdin := &blockingInterruptWriter{
		started: make(chan struct{}),
		release: make(chan struct{}),
	}
	runtime := New(stdin, Config{}, Callbacks{})
	runtime.threadID = "thread-1"
	runtime.turnID = "turn-1"

	interruptDone := make(chan error, 1)
	go func() { interruptDone <- runtime.Interrupt() }()
	<-stdin.started

	completionDone := make(chan struct{})
	go func() {
		runtime.complete("completed", nil)
		close(completionDone)
	}()
	select {
	case <-completionDone:
		close(stdin.release)
		<-interruptDone
		t.Fatal("completion overtook an in-flight interrupt write")
	case <-time.After(20 * time.Millisecond):
	}

	close(stdin.release)
	if err := <-interruptDone; err != nil {
		t.Fatal(err)
	}
	select {
	case <-completionDone:
	case <-time.After(time.Second):
		t.Fatal("completion remained blocked after interrupt write")
	}
}

type blockingInterruptWriter struct {
	bytes.Buffer
	started chan struct{}
	release chan struct{}
}

func (w *blockingInterruptWriter) Write(p []byte) (int, error) {
	close(w.started)
	<-w.release
	return w.Buffer.Write(p)
}

func rpcLines(t *testing.T, raw string) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for _, line := range bytes.Split([]byte(raw), []byte("\n")) {
		if len(line) == 0 {
			continue
		}
		var value map[string]any
		if err := json.Unmarshal(line, &value); err != nil {
			t.Fatalf("decode %q: %v", line, err)
		}
		lines = append(lines, value)
	}
	return lines
}

func assertRPC(t *testing.T, got map[string]any, method string, params map[string]any) {
	t.Helper()
	if got["method"] != method || !reflect.DeepEqual(got["params"], params) {
		t.Fatalf("RPC = %#v, want method %q params %#v", got, method, params)
	}
}
