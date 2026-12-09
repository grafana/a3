package acp

import (
	"testing"
)

func TestSteerDuringStartupFollowsOriginalPrompt(t *testing.T) {
	stdin := &recordingWriteCloser{}
	done := make(chan Completion, 1)
	r := NewRuntime(stdin, Config{Agent: "opencode", Prompt: "first"}, Callbacks{Complete: func(c Completion) { done <- c }})
	if err := r.Start(); err != nil {
		t.Fatal(err)
	}
	if err := r.FinishInput(); err != nil {
		t.Fatal(err)
	}
	steered := make(chan error, 1)
	go func() { steered <- r.Steer(t.Context(), "second") }()
	r.HandleLine(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1}}`)
	assertRequest(t, stdin.line(1), 2, "session/new", map[string]any{"cwd": "", "mcpServers": []any{}})
	r.HandleLine(`{"jsonrpc":"2.0","id":2,"result":{"sessionId":"sid"}}`)
	for i, text := range []string{"first", "second"} {
		assertRequest(t, stdin.line(i+2), i+3, "session/prompt", map[string]any{"sessionId": "sid", "prompt": []any{map[string]any{"type": "text", "text": text}}})
	}
	r.HandleLine(`{"jsonrpc":"2.0","id":3,"result":{"stopReason":"end_turn"}}`)
	if r.Completed() {
		t.Fatal("turn settled before the steer was answered")
	}
	r.HandleLine(`{"jsonrpc":"2.0","id":4,"result":{"stopReason":"end_turn"}}`)
	if err := <-steered; err != nil {
		t.Fatal(err)
	}
	if c := <-done; c.Status != "completed" {
		t.Fatalf("completion = %+v", c)
	}
}
