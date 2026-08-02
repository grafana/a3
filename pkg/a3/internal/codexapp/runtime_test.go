// Test overview:
//
// System under test: the internal Codex app-server JSON-RPC runtime.
// These tests exercise initialization, thread and turn startup, event mapping, interruption, and terminal reconciliation.
// The suite protects protocol sequencing and provider-neutral callbacks without exposing wire types publicly.

package codexapp

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"
)

func TestRuntimeHandshakeStartsNewThreadAndTurn(t *testing.T) {
	t.Parallel()

	var stdin bytes.Buffer
	var conversations []string
	runtime := New(&stdin, Config{Prompt: "hello", Workdir: "/workspace"}, Callbacks{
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
	assertRPC(t, lines[2], "thread/start", map[string]any{"cwd": "/workspace", "approvalPolicy": "never"})

	runtime.HandleLine(`{"jsonrpc":"2.0","id":2,"result":{"thread":{"id":"thread-1"}}}`)
	if !reflect.DeepEqual(conversations, []string{"thread-1"}) {
		t.Fatalf("conversations = %#v", conversations)
	}
	lines = rpcLines(t, stdin.String())
	assertRPC(t, lines[3], "turn/start", map[string]any{
		"threadId": "thread-1",
		"input":    []any{map[string]any{"type": "text", "text": "hello"}},
	})
}

func TestRuntimeResumesConversation(t *testing.T) {
	t.Parallel()

	var stdin bytes.Buffer
	runtime := New(&stdin, Config{Prompt: "again", Conversation: "thread-old"}, Callbacks{})
	if err := runtime.Start(); err != nil {
		t.Fatal(err)
	}
	runtime.HandleLine(`{"jsonrpc":"2.0","id":1,"result":{}}`)
	lines := rpcLines(t, stdin.String())
	assertRPC(t, lines[2], "thread/resume", map[string]any{"threadId": "thread-old"})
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
