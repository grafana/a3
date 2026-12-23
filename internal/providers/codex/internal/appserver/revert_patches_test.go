// Tests for the Grafana-local thread/revert patch. Not in upstream
// github.com/grafana/a3.
package codexapp

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

type sentRequest struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params map[string]any  `json:"params"`
}

func lastRequest(t *testing.T, stdin *bytes.Buffer) sentRequest {
	t.Helper()
	lines := strings.Split(strings.TrimSpace(stdin.String()), "\n")
	var request sentRequest
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &request); err != nil {
		t.Fatalf("decode the last request: %v", err)
	}
	return request
}

func TestRevertRunsBeforeTheTurnStarts(t *testing.T) {
	var stdin bytes.Buffer
	runtime := New(&stdin, Config{Conversation: "thread-1", Prompt: "Again", RevertBeforeTurn: "turn-2"}, Callbacks{})
	if err := runtime.Start(); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	runtime.HandleLine(`{"jsonrpc":"2.0","id":1,"result":{}}`)
	runtime.HandleLine(`{"jsonrpc":"2.0","id":2,"result":{"thread":{"id":"thread-1"}}}`)

	revert := lastRequest(t, &stdin)
	if revert.Method != "thread/revert" || revert.Params["threadId"] != "thread-1" || revert.Params["beforeTurnId"] != "turn-2" {
		t.Fatalf("last request = %s %v, want thread/revert of thread-1 before turn-2", revert.Method, revert.Params)
	}
	runtime.HandleLine(`{"jsonrpc":"2.0","id":` + string(revert.ID) + `,"result":{"thread":{"id":"thread-1"}}}`)
	if start := lastRequest(t, &stdin); start.Method != "turn/start" {
		t.Fatalf("last request = %s, want turn/start after the revert", start.Method)
	}
}

func TestARefusedRevertFailsTheTurn(t *testing.T) {
	var stdin bytes.Buffer
	var completion Completion
	runtime := New(&stdin, Config{Conversation: "thread-1", Prompt: "Again", RevertBeforeTurn: "turn-2"}, Callbacks{
		Complete: func(done Completion) { completion = done },
	})
	if err := runtime.Start(); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	runtime.HandleLine(`{"jsonrpc":"2.0","id":1,"result":{}}`)
	runtime.HandleLine(`{"jsonrpc":"2.0","id":2,"result":{"thread":{"id":"thread-1"}}}`)
	revert := lastRequest(t, &stdin)
	runtime.HandleLine(`{"jsonrpc":"2.0","id":` + string(revert.ID) + `,"error":{"code":-32600,"message":"unknown turn"}}`)

	if completion.Err == nil || !strings.Contains(completion.Err.Error(), "unknown turn") {
		t.Fatalf("completion = %+v, want the refusal", completion)
	}
	if lastRequest(t, &stdin).Method == "turn/start" {
		t.Fatal("the turn started after a refused revert")
	}
}

func TestRevertNeedsAThread(t *testing.T) {
	if err := New(&bytes.Buffer{}, Config{RevertBeforeTurn: "turn-2"}, Callbacks{}).Start(); err == nil {
		t.Fatal("Start() error = nil, want an error without a thread")
	}
}
