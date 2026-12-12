// Tests for the Grafana-local patch that stops one subagent. Not in upstream
// github.com/grafana/a3.
package codexapp

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/grafana/a3/internal/providers"
)

// childRuntime is a running root turn whose subagent thread "child" runs its
// turn "child-turn".
func childRuntime(t *testing.T) (*Runtime, *lockedBuffer, *[]error) {
	t.Helper()
	runtime, out, failures := steeringRuntime(t)
	runtime.HandleLine(`{"method":"turn/started","params":{"threadId":"child","turn":{"id":"child-turn","status":"inProgress"}}}`)
	return runtime, out, failures
}

func stopThreadAndAnswer(t *testing.T, runtime *Runtime, out *lockedBuffer, answer func(id json.RawMessage) string) error {
	t.Helper()
	result := make(chan error, 1)
	go func() { result <- runtime.StopThread(context.Background(), "child") }()
	var request struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params map[string]any  `json:"params"`
	}
	select {
	case line := <-out.lines:
		if err := json.Unmarshal([]byte(line), &request); err != nil {
			t.Fatalf("decode request: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("no turn/interrupt request")
	}
	if request.Method != "turn/interrupt" || request.Params["threadId"] != "child" || request.Params["turnId"] != "child-turn" {
		t.Fatalf("request = %+v, want turn/interrupt of the child's turn", request)
	}
	runtime.HandleLine(answer(request.ID))
	select {
	case err := <-result:
		return err
	case <-time.After(time.Second):
		t.Fatal("StopThread did not return")
		return nil
	}
}

func TestStopThreadInterruptsTheChildsTurnOnly(t *testing.T) {
	runtime, out, failures := childRuntime(t)
	err := stopThreadAndAnswer(t, runtime, out, func(id json.RawMessage) string {
		return `{"id":` + string(id) + `,"result":{}}`
	})
	if err != nil {
		t.Fatalf("StopThread() error = %v", err)
	}
	runtime.HandleLine(`{"method":"turn/completed","params":{"threadId":"child","turn":{"id":"child-turn","status":"interrupted"}}}`)
	if len(*failures) != 0 || runtime.Completed() {
		t.Fatalf("stopping a subagent must leave the root turn running: failures=%v", *failures)
	}
	if got := runtime.threads["child"].Status; got != "stopped" {
		t.Fatalf("child status = %q, want stopped", got)
	}
}

func TestARefusedThreadStopLeavesTheTurnRunning(t *testing.T) {
	runtime, out, failures := childRuntime(t)
	err := stopThreadAndAnswer(t, runtime, out, func(id json.RawMessage) string {
		return `{"id":` + string(id) + `,"error":{"code":-32600,"message":"turn not found"}}`
	})
	if err == nil || !strings.Contains(err.Error(), "turn not found") {
		t.Fatalf("StopThread() error = %v, want the refusal", err)
	}
	if len(*failures) != 0 || runtime.Completed() {
		t.Fatalf("a refused stop must not end the run: failures=%v", *failures)
	}
}

func TestStopThreadRefusesAThreadWithNoRunningTurn(t *testing.T) {
	runtime, _, _ := childRuntime(t)
	if err := runtime.StopThread(context.Background(), "other"); !errors.Is(err, providers.ErrThreadNotRunning) {
		t.Fatalf("unknown thread: error = %v, want ErrThreadNotRunning", err)
	}
	runtime.HandleLine(`{"method":"turn/completed","params":{"threadId":"child","turn":{"id":"child-turn","status":"completed"}}}`)
	if err := runtime.StopThread(context.Background(), "child"); !errors.Is(err, providers.ErrThreadNotRunning) {
		t.Fatalf("ended thread: error = %v, want ErrThreadNotRunning", err)
	}
	// The root thread is the turn, not a subagent.
	if err := runtime.StopThread(context.Background(), "thread-1"); !errors.Is(err, providers.ErrThreadNotRunning) {
		t.Fatalf("root thread: error = %v, want ErrThreadNotRunning", err)
	}
	runtime.complete("completed", nil)
	if err := runtime.StopThread(context.Background(), "child"); !errors.Is(err, ErrTurnSettled) {
		t.Fatalf("after the turn: error = %v, want ErrTurnSettled", err)
	}
}
