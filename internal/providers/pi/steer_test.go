// Tests for the Grafana-local steering patch. Not in upstream github.com/grafana/a3.
package pi

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

type lineInput struct {
	lines chan string
}

func (l *lineInput) Write(p []byte) (int, error) {
	for _, line := range strings.Split(strings.TrimSpace(string(p)), "\n") {
		l.lines <- line
	}
	return len(p), nil
}

func (*lineInput) Close() error { return nil }

type piCommand struct {
	ID                string `json:"id"`
	Type              string `json:"type"`
	Message           string `json:"message"`
	StreamingBehavior string `json:"streamingBehavior"`
	// CustomInstructions is on compact.
	CustomInstructions string `json:"customInstructions"`
	// EntryID is on fork, and Since on get_entries.
	EntryID string `json:"entryId"`
	Since   string `json:"since"`
}

func (l *lineInput) next(t *testing.T) piCommand {
	t.Helper()
	select {
	case line := <-l.lines:
		var command piCommand
		if err := json.Unmarshal([]byte(line), &command); err != nil {
			t.Fatalf("decode command: %v", err)
		}
		return command
	case <-time.After(time.Second):
		t.Fatal("no Pi command")
		return piCommand{}
	}
}

type failures struct {
	mu   sync.Mutex
	errs []error
}

func (f *failures) add(err error) {
	f.mu.Lock()
	f.errs = append(f.errs, err)
	f.mu.Unlock()
}

func (f *failures) list() []error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]error(nil), f.errs...)
}

// runningTurn starts a turn the way a3 does: the prompt, then closed input.
func runningTurn(t *testing.T) (*Runtime, *lineInput, *failures) {
	t.Helper()
	input := &lineInput{lines: make(chan string, 8)}
	failed := &failures{}
	runtime := NewRuntime(input, RuntimeCallbacks{Error: failed.add})
	if err := runtime.Send(context.Background(), "Run the tests."); err != nil {
		t.Fatalf("Send() error = %v", err)
	}
	prompt := input.next(t)
	runtime.HandleLine(`{"type":"response","id":"` + prompt.ID + `","command":"prompt","success":true}`)
	if err := runtime.FinishInput(); err != nil {
		t.Fatalf("FinishInput() error = %v", err)
	}
	return runtime, input, failed
}

func steer(runtime *Runtime) <-chan error {
	result := make(chan error, 1)
	go func() { result <- runtime.Steer(context.Background(), "Also check the README.") }()
	return result
}

func wait(t *testing.T, result <-chan error) error {
	t.Helper()
	select {
	case err := <-result:
		return err
	case <-time.After(time.Second):
		t.Fatal("Steer did not return")
		return nil
	}
}

func TestSteerSendsAPromptToSteerTheRunningTurn(t *testing.T) {
	runtime, input, failed := runningTurn(t)

	result := steer(runtime)
	command := input.next(t)
	if command.Type != "prompt" || command.StreamingBehavior != "steer" || command.Message != "Also check the README." {
		t.Fatalf("command = %+v, want a prompt sent to steer", command)
	}
	runtime.HandleLine(`{"type":"response","id":"` + command.ID + `","command":"prompt","success":true}`)
	if err := wait(t, result); err != nil {
		t.Fatalf("Steer() error = %v", err)
	}
	if errs := failed.list(); len(errs) != 0 {
		t.Fatalf("the turn failed: %v", errs)
	}
}

func TestRefusedSteerLeavesTheTurnRunning(t *testing.T) {
	runtime, input, failed := runningTurn(t)

	result := steer(runtime)
	command := input.next(t)
	runtime.HandleLine(`{"type":"response","id":"` + command.ID + `","command":"prompt","success":false,"error":"busy"}`)
	if err := wait(t, result); err == nil || !strings.Contains(err.Error(), "busy") {
		t.Fatalf("Steer() error = %v, want the refusal", err)
	}
	if errs := failed.list(); len(errs) != 0 {
		t.Fatalf("a refused steer failed the turn: %v", errs)
	}
	// The turn still settles as before.
	runtime.HandleLine(`{"type":"agent_settled"}`)
	if state := input.next(t); state.Type != "get_state" {
		t.Fatalf("command = %+v, want get_state", state)
	}
}

func TestSteerBeforeTheTurnOrAfterItSettledIsRefused(t *testing.T) {
	input := &lineInput{lines: make(chan string, 8)}
	idle := NewRuntime(input, RuntimeCallbacks{})
	if err := idle.Steer(context.Background(), "hi"); !errors.Is(err, ErrTurnSettled) {
		t.Fatalf("Steer() before a prompt error = %v, want ErrTurnSettled", err)
	}

	runtime, input, _ := runningTurn(t)
	runtime.HandleLine(`{"type":"agent_settled"}`)
	if state := input.next(t); state.Type != "get_state" {
		t.Fatalf("command = %+v, want get_state", state)
	}
	if err := runtime.Steer(context.Background(), "hi"); !errors.Is(err, ErrTurnSettled) {
		t.Fatalf("Steer() after the turn settled error = %v, want ErrTurnSettled", err)
	}
}

// A steer that reaches Pi just after its run ended starts a new run, so the
// turn waits for that run instead of settling.
func TestTurnWaitsForASteerThatRacesTheEnd(t *testing.T) {
	runtime, input, failed := runningTurn(t)

	result := steer(runtime)
	command := input.next(t)
	runtime.HandleLine(`{"type":"agent_settled"}`)
	runtime.HandleLine(`{"type":"response","id":"` + command.ID + `","command":"prompt","success":true}`)
	if err := wait(t, result); err != nil {
		t.Fatalf("Steer() error = %v", err)
	}
	state := input.next(t)
	if state.Type != "get_state" {
		t.Fatalf("command = %+v, want get_state once the steer was answered", state)
	}
	runtime.HandleLine(`{"type":"response","id":"` + state.ID + `","command":"get_state","success":true,"data":{"sessionId":"s1","isStreaming":true}}`)
	if runtime.Completed() {
		t.Fatal("the turn completed while Pi ran the steered message")
	}
	runtime.HandleLine(`{"type":"agent_settled"}`)
	state = input.next(t)
	runtime.HandleLine(`{"type":"response","id":"` + state.ID + `","command":"get_state","success":true,"data":{"sessionId":"s1"}}`)
	if !runtime.Completed() {
		t.Fatal("the turn did not complete after the steered run")
	}
	if errs := failed.list(); len(errs) != 0 {
		t.Fatalf("the turn failed: %v", errs)
	}
}

func TestSteerWaitingWhenPiFailsReturnsTheFailure(t *testing.T) {
	runtime, input, _ := runningTurn(t)

	result := steer(runtime)
	_ = input.next(t)
	runtime.HandleLine(`not json`)
	if err := wait(t, result); err == nil || !strings.Contains(err.Error(), "decode pi rpc line") {
		t.Fatalf("Steer() error = %v, want the runtime failure", err)
	}
}
