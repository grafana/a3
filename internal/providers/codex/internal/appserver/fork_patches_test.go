// Tests for the Grafana-local patch that forks a thread another Codex client holds
// open. Not in upstream github.com/grafana/a3.
package codexapp

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/grafana/a3/internal/providers"
)

const activeWriterRefusal = `{"jsonrpc":"2.0","id":2,"error":{"code":-32600,"message":"thread thread-1 already has an active writer"}}`

func TestARefusedResumeContinuesInAFork(t *testing.T) {
	var stdin bytes.Buffer
	var conversations []string
	var completion Completion
	runtime := New(&stdin, Config{ForkOnBusy: true,
		Conversation: "thread-1", Prompt: "Again", Workdir: "/repo", Sandbox: "workspace-write",
		DeveloperInstructions: "Be brief.",
	}, Callbacks{
		Conversation: func(id string) error {
			conversations = append(conversations, id)
			return nil
		},
		Complete: func(done Completion) { completion = done },
	})
	if err := runtime.Start(); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	runtime.HandleLine(`{"jsonrpc":"2.0","id":1,"result":{}}`)
	runtime.HandleLine(activeWriterRefusal)

	fork := lastRequest(t, &stdin)
	if fork.Method != "thread/fork" || fork.Params["threadId"] != "thread-1" {
		t.Fatalf("last request = %s %v, want thread/fork of thread-1", fork.Method, fork.Params)
	}
	if fork.Params["cwd"] != "/repo" || fork.Params["sandbox"] != "workspace-write" ||
		fork.Params["approvalPolicy"] != "on-request" || fork.Params["developerInstructions"] != "Be brief." {
		t.Fatalf("thread/fork params = %v, want the resume's settings", fork.Params)
	}
	if completion.Status != "" {
		t.Fatalf("completion = %+v, want the turn still running", completion)
	}

	runtime.HandleLine(`{"jsonrpc":"2.0","id":` + string(fork.ID) + `,"result":{"thread":{"id":"thread-2"}}}`)
	start := lastRequest(t, &stdin)
	if start.Method != "turn/start" || start.Params["threadId"] != "thread-2" {
		t.Fatalf("last request = %s %v, want turn/start in the fork", start.Method, start.Params)
	}
	if len(conversations) != 1 || conversations[0] != "thread-2" {
		t.Fatalf("conversations = %v, want the fork saved as the chat's thread", conversations)
	}
}

func TestAForkReplacesTheRevertOfARefusedResume(t *testing.T) {
	var stdin bytes.Buffer
	runtime := New(&stdin, Config{ForkOnBusy: true, Conversation: "thread-1", Prompt: "Again", RevertBeforeTurn: "turn-2"}, Callbacks{})
	if err := runtime.Start(); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	runtime.HandleLine(`{"jsonrpc":"2.0","id":1,"result":{}}`)
	runtime.HandleLine(activeWriterRefusal)

	fork := lastRequest(t, &stdin)
	if fork.Method != "thread/fork" || fork.Params["beforeTurnId"] != "turn-2" {
		t.Fatalf("last request = %s %v, want thread/fork before turn-2", fork.Method, fork.Params)
	}
	runtime.HandleLine(`{"jsonrpc":"2.0","id":` + string(fork.ID) + `,"result":{"thread":{"id":"thread-2"}}}`)
	if start := lastRequest(t, &stdin); start.Method != "turn/start" {
		t.Fatalf("last request = %s, want turn/start without a thread/revert", start.Method)
	}
}

func TestARefusedForkReportsTheBusySession(t *testing.T) {
	var stdin bytes.Buffer
	var completion Completion
	runtime := New(&stdin, Config{ForkOnBusy: true, Conversation: "thread-1", Prompt: "Again"}, Callbacks{
		Complete: func(done Completion) { completion = done },
	})
	if err := runtime.Start(); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	runtime.HandleLine(`{"jsonrpc":"2.0","id":1,"result":{}}`)
	runtime.HandleLine(activeWriterRefusal)
	fork := lastRequest(t, &stdin)
	runtime.HandleLine(`{"jsonrpc":"2.0","id":` + string(fork.ID) + `,"error":{"code":-32600,"message":"no rollout found"}}`)

	if !errors.Is(completion.Err, providers.ErrSessionBusy) {
		t.Fatalf("completion error = %v, want ErrSessionBusy", completion.Err)
	}
	for _, want := range []string{"already has an active writer", "thread/fork: no rollout found"} {
		if !strings.Contains(completion.Err.Error(), want) {
			t.Fatalf("completion error = %q, want it to contain %q", completion.Err, want)
		}
	}
	if lastRequest(t, &stdin).Method == "turn/start" {
		t.Fatal("the turn started after a refused fork")
	}
}

func TestAStoppedTurnDoesNotFork(t *testing.T) {
	var stdin bytes.Buffer
	runtime := New(&stdin, Config{ForkOnBusy: true, Conversation: "thread-1", Prompt: "Again"}, Callbacks{})
	if err := runtime.Start(); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	runtime.HandleLine(`{"jsonrpc":"2.0","id":1,"result":{}}`)
	if err := runtime.Stop(); err != nil {
		t.Fatalf("Stop() error = %v", err)
	}
	runtime.HandleLine(activeWriterRefusal)

	if method := lastRequest(t, &stdin).Method; method != "thread/resume" {
		t.Fatalf("last request = %s, want no request after the refused resume of a stopped turn", method)
	}
}

func TestAForkAnsweredAfterStopStartsNoTurn(t *testing.T) {
	var stdin bytes.Buffer
	var conversations []string
	runtime := New(&stdin, Config{ForkOnBusy: true, Conversation: "thread-1", Prompt: "Again"}, Callbacks{
		Conversation: func(id string) error {
			conversations = append(conversations, id)
			return nil
		},
	})
	if err := runtime.Start(); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	runtime.HandleLine(`{"jsonrpc":"2.0","id":1,"result":{}}`)
	runtime.HandleLine(activeWriterRefusal)
	fork := lastRequest(t, &stdin)
	if err := runtime.Stop(); err != nil {
		t.Fatalf("Stop() error = %v", err)
	}
	runtime.HandleLine(`{"jsonrpc":"2.0","id":` + string(fork.ID) + `,"result":{"thread":{"id":"thread-2"}}}`)

	if method := lastRequest(t, &stdin).Method; method == "turn/start" {
		t.Fatal("the turn started in the fork after Stop")
	}
	if len(conversations) != 0 {
		t.Fatalf("conversations = %v, want the chat kept on its thread", conversations)
	}
}

func TestBusyResumeRequiresExplicitForkPermission(t *testing.T) {
	var stdin bytes.Buffer
	var done Completion
	r := New(&stdin, Config{Conversation: "thread-1", Prompt: "hello"}, Callbacks{Complete: func(c Completion) { done = c }})
	if err := r.Start(); err != nil {
		t.Fatal(err)
	}
	r.HandleLine(`{"jsonrpc":"2.0","id":1,"result":{}}`)
	r.HandleLine(activeWriterRefusal)
	if !errors.Is(done.Err, providers.ErrSessionBusy) {
		t.Fatalf("expected session busy, got %+v", done)
	}
	if lastRequest(t, &stdin).Method == "thread/fork" {
		t.Fatal("busy resume silently forked the session")
	}
}
