// Tests for the Grafana-local steering patch. Not in upstream github.com/grafana/a3.
package claude

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type closingWriter struct {
	lines  chan string
	closed atomic.Bool
}

func (w *closingWriter) Write(p []byte) (int, error) {
	for _, line := range strings.Split(strings.TrimSpace(string(p)), "\n") {
		w.lines <- line
	}
	return len(p), nil
}

func (w *closingWriter) Close() error {
	w.closed.Store(true)
	return nil
}

type sentMessage struct {
	Type     string `json:"type"`
	UUID     string `json:"uuid"`
	Priority string `json:"priority"`
	Message  struct {
		Content any `json:"content"`
	} `json:"message"`
}

func (w *closingWriter) next(t *testing.T) sentMessage {
	t.Helper()
	select {
	case line := <-w.lines:
		var message sentMessage
		if err := json.Unmarshal([]byte(line), &message); err != nil {
			t.Fatalf("decode message: %v", err)
		}
		return message
	case <-time.After(time.Second):
		t.Fatal("no message")
		return sentMessage{}
	}
}

func lifecycle(uuid, state string) string {
	return `{"type":"command_lifecycle","command_uuid":"` + uuid + `","state":"` + state + `","session_id":"s1"}`
}

func result(uuids ...string) string {
	encoded, _ := json.Marshal(uuids)
	return `{"type":"result","subtype":"success","result":"done","session_id":"s1","user_message_uuids":` + string(encoded) + `}`
}

// claudeTurn starts a turn the way a3 does, with closed input, and returns
// the prompt's UUID. progress makes Claude Code report the prompt's progress.
func claudeTurn(t *testing.T, progress bool) (*Runtime, *closingWriter, string) {
	t.Helper()
	stdin := &closingWriter{lines: make(chan string, 8)}
	runtime := NewRuntime(stdin, RuntimeConfig{Prompt: "Run the tests."}, RuntimeCallbacks{})
	if err := runtime.Start(); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	_ = stdin.next(t)
	runtime.HandleLine(`{"type":"control_response","response":{"subtype":"success","request_id":"a3-initialize","response":{}}}`)
	prompt := stdin.next(t)
	if prompt.Type != "user" || prompt.UUID == "" {
		t.Fatalf("prompt = %+v, want a user message with a UUID", prompt)
	}
	if err := runtime.FinishInput(); err != nil {
		t.Fatalf("FinishInput() error = %v", err)
	}
	if progress {
		runtime.HandleLine(lifecycle(prompt.UUID, "started"))
	}
	return runtime, stdin, prompt.UUID
}

// startSteer steers the turn and returns the steered message and the
// result of Steer.
func startSteer(t *testing.T, runtime *Runtime, stdin *closingWriter) (sentMessage, <-chan error) {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- runtime.Steer(context.Background(), "Also check the README.", nil) }()
	message := stdin.next(t)
	if message.Type != "user" || message.UUID == "" || message.Priority != "next" || message.Message.Content != "Also check the README." {
		t.Fatalf("steer = %+v, want a user message with a UUID and priority next", message)
	}
	return message, done
}

func steerResult(t *testing.T, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(time.Second):
		t.Fatal("Steer did not return")
		return nil
	}
}

func TestSteerJoinsTheRunningReply(t *testing.T) {
	runtime, stdin, prompt := claudeTurn(t, true)

	steer, done := startSteer(t, runtime, stdin)
	runtime.HandleLine(lifecycle(steer.UUID, "queued"))
	if err := steerResult(t, done); err != nil {
		t.Fatalf("Steer() error = %v", err)
	}
	runtime.HandleLine(lifecycle(steer.UUID, "started"))
	runtime.HandleLine(lifecycle(steer.UUID, "completed"))
	if stdin.closed.Load() {
		t.Fatal("input closed before the reply's result")
	}
	runtime.HandleLine(result(prompt, steer.UUID))
	if !stdin.closed.Load() || !runtime.Completed() {
		t.Fatal("the turn did not end at the result that answered both messages")
	}
}

// A steer that comes as the reply ends gets a second reply; the input stays
// open for its result.
func TestSteerAfterTheReplyKeepsTheTurnForTheSecondReply(t *testing.T) {
	runtime, stdin, prompt := claudeTurn(t, true)

	steer, done := startSteer(t, runtime, stdin)
	runtime.HandleLine(lifecycle(steer.UUID, "queued"))
	if err := steerResult(t, done); err != nil {
		t.Fatalf("Steer() error = %v", err)
	}
	runtime.HandleLine(result(prompt))
	runtime.HandleLine(lifecycle(prompt, "completed"))
	if stdin.closed.Load() || runtime.Completed() {
		t.Fatal("the turn ended before the steered message's reply")
	}
	runtime.HandleLine(lifecycle(steer.UUID, "started"))
	runtime.HandleLine(lifecycle(steer.UUID, "completed"))
	if stdin.closed.Load() || runtime.Completed() {
		t.Fatal("the turn ended at command_lifecycle completed before the second reply's result")
	}
	runtime.HandleLine(result(steer.UUID))
	if !stdin.closed.Load() || !runtime.Completed() {
		t.Fatal("the turn did not end after the second reply")
	}
}

func TestSteerStartedThenCancelledStillClosesInput(t *testing.T) {
	runtime, stdin, prompt := claudeTurn(t, true)

	steer, done := startSteer(t, runtime, stdin)
	runtime.HandleLine(lifecycle(steer.UUID, "queued"))
	if err := steerResult(t, done); err != nil {
		t.Fatalf("Steer() error = %v", err)
	}
	runtime.HandleLine(result(prompt))
	runtime.HandleLine(lifecycle(prompt, "completed"))
	runtime.HandleLine(lifecycle(steer.UUID, "started"))
	if stdin.closed.Load() || runtime.Completed() {
		t.Fatal("input closed while the started steer was still active")
	}
	runtime.HandleLine(lifecycle(steer.UUID, "cancelled"))
	if !stdin.closed.Load() || !runtime.Completed() {
		t.Fatal("input stayed open after a started steer was cancelled without a result")
	}
}

func TestADroppedSteerIsRefusedAndLetsTheTurnEnd(t *testing.T) {
	runtime, stdin, prompt := claudeTurn(t, true)

	steer, done := startSteer(t, runtime, stdin)
	runtime.HandleLine(lifecycle(steer.UUID, "cancelled"))
	if err := steerResult(t, done); !errors.Is(err, ErrSteerDropped) {
		t.Fatalf("Steer() error = %v, want ErrSteerDropped", err)
	}
	runtime.HandleLine(result(prompt))
	if !stdin.closed.Load() {
		t.Fatal("the input stayed open for a dropped steer")
	}
}

func TestSteerNeedsAClaudeCodeThatReportsProgress(t *testing.T) {
	runtime, _, _ := claudeTurn(t, false)
	// An older Claude Code begins answering without emitting command_lifecycle.
	runtime.HandleLine(`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"hi"}}}`)
	if err := runtime.Steer(context.Background(), "hi", nil); !errors.Is(err, ErrSteerUnsupported) {
		t.Fatalf("Steer() error = %v, want ErrSteerUnsupported", err)
	}
}

func TestSteerWaitsForInitializeAndInitialPromptProgress(t *testing.T) {
	t.Run("before initialize finishes", func(t *testing.T) {
		stdin := &closingWriter{lines: make(chan string, 8)}
		runtime := NewRuntime(stdin, RuntimeConfig{Prompt: "Run the tests."}, RuntimeCallbacks{})
		if err := runtime.Start(); err != nil {
			t.Fatalf("Start() error = %v", err)
		}
		_ = stdin.next(t) // a3-initialize

		done := make(chan error, 1)
		go func() { done <- runtime.Steer(context.Background(), "Also check the README.", nil) }()
		select {
		case err := <-done:
			t.Fatalf("Steer() returned before initialize: %v", err)
		case <-time.After(30 * time.Millisecond):
		}

		runtime.HandleLine(`{"type":"control_response","response":{"subtype":"success","request_id":"a3-initialize","response":{}}}`)
		prompt := stdin.next(t)
		if err := runtime.FinishInput(); err != nil {
			t.Fatalf("FinishInput() error = %v", err)
		}
		runtime.HandleLine(lifecycle(prompt.UUID, "started"))

		steer := stdin.next(t)
		if steer.Message.Content != "Also check the README." {
			t.Fatalf("steer = %+v, want steered text", steer)
		}
		runtime.HandleLine(lifecycle(steer.UUID, "queued"))
		if err := steerResult(t, done); err != nil {
			t.Fatalf("Steer() error = %v", err)
		}
	})

	t.Run("after initialize before first command_lifecycle", func(t *testing.T) {
		runtime, stdin, prompt := claudeTurn(t, false)
		done := make(chan error, 1)
		go func() { done <- runtime.Steer(context.Background(), "Also check the README.", nil) }()
		select {
		case err := <-done:
			t.Fatalf("Steer() returned before initial command_lifecycle: %v", err)
		case <-time.After(30 * time.Millisecond):
		}

		runtime.HandleLine(lifecycle(prompt, "started"))
		steer := stdin.next(t)
		runtime.HandleLine(lifecycle(steer.UUID, "queued"))
		if err := steerResult(t, done); err != nil {
			t.Fatalf("Steer() error = %v", err)
		}
	})

	t.Run("stop before initialize wakes waiting steer", func(t *testing.T) {
		stdin := &closingWriter{lines: make(chan string, 8)}
		runtime := NewRuntime(stdin, RuntimeConfig{Prompt: "Run the tests."}, RuntimeCallbacks{})
		if err := runtime.Start(); err != nil {
			t.Fatalf("Start() error = %v", err)
		}
		_ = stdin.next(t)

		done := make(chan error, 1)
		go func() { done <- runtime.Steer(context.Background(), "Also check the README.", nil) }()
		if err := runtime.Stop(); err != nil {
			t.Fatalf("Stop() error = %v", err)
		}
		if err := steerResult(t, done); !errors.Is(err, ErrTurnSettled) {
			t.Fatalf("Steer() error = %v, want ErrTurnSettled", err)
		}
	})

	t.Run("older Claude Code answering wakes waiting steer with ErrSteerUnsupported", func(t *testing.T) {
		runtime, _, _ := claudeTurn(t, false)
		done := make(chan error, 1)
		go func() { done <- runtime.Steer(context.Background(), "Also check the README.", nil) }()
		runtime.HandleLine(`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"working"}]}}`)
		if err := steerResult(t, done); !errors.Is(err, ErrSteerUnsupported) {
			t.Fatalf("Steer() error = %v, want ErrSteerUnsupported", err)
		}
	})
}

func TestSteerBeforeTheTurnOrAfterItEndedIsRefused(t *testing.T) {
	stdin := &closingWriter{lines: make(chan string, 8)}
	idle := NewRuntime(stdin, RuntimeConfig{Prompt: "hi"}, RuntimeCallbacks{})
	if err := idle.Steer(context.Background(), "hi", nil); !errors.Is(err, ErrTurnNotStarted) {
		t.Fatalf("Steer() before the prompt error = %v, want ErrTurnNotStarted", err)
	}

	runtime, _, prompt := claudeTurn(t, true)
	runtime.HandleLine(result(prompt))
	if err := runtime.Steer(context.Background(), "hi", nil); !errors.Is(err, ErrTurnSettled) {
		t.Fatalf("Steer() after the result error = %v, want ErrTurnSettled", err)
	}
}

func TestStopAnswersAWaitingSteer(t *testing.T) {
	runtime, stdin, _ := claudeTurn(t, true)

	_, done := startSteer(t, runtime, stdin)
	if err := runtime.Stop(); err != nil {
		t.Fatalf("Stop() error = %v", err)
	}
	if err := steerResult(t, done); !errors.Is(err, ErrTurnSettled) {
		t.Fatalf("Steer() error = %v, want ErrTurnSettled", err)
	}
	if !stdin.closed.Load() {
		t.Fatal("Stop left the input open")
	}
}

// queuedSteer steers the turn, lets Claude Code queue the message and
// returns its UUID and a count of the drops it reported.
func queuedSteer(t *testing.T, runtime *Runtime, stdin *closingWriter) (string, *atomic.Int32) {
	t.Helper()
	var drops atomic.Int32
	done := make(chan error, 1)
	go func() {
		done <- runtime.Steer(context.Background(), "Also check the README.", func() { drops.Add(1) })
	}()
	message := stdin.next(t)
	runtime.HandleLine(lifecycle(message.UUID, "queued"))
	if err := steerResult(t, done); err != nil {
		t.Fatalf("Steer() error = %v", err)
	}
	return message.UUID, &drops
}

func TestAQueuedSteerThatClaudeCodeDropsIsReported(t *testing.T) {
	for _, state := range []string{"cancelled", "discarded", "refused"} {
		t.Run(state, func(t *testing.T) {
			runtime, stdin, _ := claudeTurn(t, true)
			id, drops := queuedSteer(t, runtime, stdin)

			runtime.HandleLine(lifecycle(id, state))
			runtime.HandleLine(lifecycle(id, state))
			if got := drops.Load(); got != 1 {
				t.Fatalf("drops = %d, want 1", got)
			}
		})
	}
}

func TestAnAnsweredSteerIsNotReportedAsDropped(t *testing.T) {
	runtime, stdin, prompt := claudeTurn(t, true)
	id, drops := queuedSteer(t, runtime, stdin)

	runtime.HandleLine(lifecycle(id, "started"))
	runtime.HandleLine(result(prompt, id))
	runtime.DropUnansweredSteers()
	if got := drops.Load(); got != 0 {
		t.Fatalf("drops = %d, want 0", got)
	}
}

// Claude Code starts a steer when it adds it to the conversation and
// completes it when the reply ends. Once it started, nothing loses it: the
// model read the message, so sending it again would deliver it twice. A
// message that Claude Code completes without a start was never read, and goes
// back to its sender.
func TestOnlyASteerThatNeverStartedIsDropped(t *testing.T) {
	for _, test := range []struct {
		name    string
		started bool
		end     func(*Runtime, string)
		want    int32
	}{
		{"stop after the start", true, func(runtime *Runtime, _ string) {
			if err := runtime.Stop(); err != nil {
				t.Fatalf("Stop() error = %v", err)
			}
		}, 0},
		{"cancelled after the start", true, func(runtime *Runtime, id string) { runtime.HandleLine(lifecycle(id, "cancelled")) }, 0},
		{"process ended after the start", true, func(runtime *Runtime, _ string) { runtime.DropUnansweredSteers() }, 0},
		{"completed after the start", true, func(runtime *Runtime, id string) { runtime.HandleLine(lifecycle(id, "completed")) }, 0},
		{"completed without a start", false, func(runtime *Runtime, id string) { runtime.HandleLine(lifecycle(id, "completed")) }, 1},
		{"stop before the start", false, func(runtime *Runtime, _ string) {
			if err := runtime.Stop(); err != nil {
				t.Fatalf("Stop() error = %v", err)
			}
		}, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			runtime, stdin, _ := claudeTurn(t, true)
			id, drops := queuedSteer(t, runtime, stdin)
			if test.started {
				runtime.HandleLine(lifecycle(id, "started"))
			}

			test.end(runtime, id)
			if got := drops.Load(); got != test.want {
				t.Fatalf("drops = %d, want %d", got, test.want)
			}
		})
	}
}

// Claude Code starts a steer when it adds it to the conversation and
// completes it when the reply ends. A stop in between loses nothing: the
// model read the message, so sending it again would deliver it twice.
func TestStopDoesNotReportAStartedSteerAsDropped(t *testing.T) {
	runtime, stdin, _ := claudeTurn(t, true)
	id, drops := queuedSteer(t, runtime, stdin)
	runtime.HandleLine(lifecycle(id, "started"))

	if err := runtime.Stop(); err != nil {
		t.Fatalf("Stop() error = %v", err)
	}
	runtime.DropUnansweredSteers()
	if got := drops.Load(); got != 0 {
		t.Fatalf("drops = %d, want 0", got)
	}
}

func TestASteerClaudeCodeNeverReadIsReportedWhenItEnds(t *testing.T) {
	runtime, stdin, prompt := claudeTurn(t, true)
	_, drops := queuedSteer(t, runtime, stdin)
	runtime.HandleLine(result(prompt))

	runtime.DropUnansweredSteers()
	if got := drops.Load(); got != 1 {
		t.Fatalf("drops = %d, want 1", got)
	}
	if !runtime.Completed() {
		t.Fatal("the turn did not complete once the steer was dropped")
	}
}

// A Stop drops a steer that Claude Code queued but did not read, so the
// caller hears of it once and can send the message again.
func TestStopReportsAQueuedSteerAsDroppedOnce(t *testing.T) {
	runtime, stdin, _ := claudeTurn(t, true)
	_, drops := queuedSteer(t, runtime, stdin)

	if err := runtime.Stop(); err != nil {
		t.Fatalf("Stop() error = %v", err)
	}
	runtime.DropUnansweredSteers()
	if got := drops.Load(); got != 1 {
		t.Fatalf("drops = %d, want 1", got)
	}
}
