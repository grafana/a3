// Tests for the Grafana-local turn/steer patch. Not in upstream github.com/grafana/a3.
package codexapp

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

type lockedBuffer struct {
	lines chan string
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	for _, line := range strings.Split(strings.TrimSpace(string(p)), "\n") {
		b.lines <- line
	}
	return len(p), nil
}

func steeringRuntime(t *testing.T) (*Runtime, *lockedBuffer, *[]error) {
	t.Helper()
	out := &lockedBuffer{lines: make(chan string, 8)}
	var failures []error
	runtime := New(out, Config{}, Callbacks{Error: func(err error) { failures = append(failures, err) }})
	runtime.threadID, runtime.turnID = "thread-1", "turn-1"
	return runtime, out, &failures
}

func steerAndAnswer(t *testing.T, runtime *Runtime, out *lockedBuffer, answer func(id json.RawMessage) string) error {
	t.Helper()
	result := make(chan error, 1)
	go func() { result <- runtime.Steer(context.Background(), "Also check the README.") }()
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
		t.Fatal("no turn/steer request")
	}
	if request.Method != "turn/steer" || request.Params["expectedTurnId"] != "turn-1" || request.Params["threadId"] != "thread-1" {
		t.Fatalf("request = %+v", request)
	}
	runtime.HandleLine(answer(request.ID))
	select {
	case err := <-result:
		return err
	case <-time.After(time.Second):
		t.Fatal("Steer did not return")
		return nil
	}
}

func TestSteerSendsTurnSteerAndReturnsTheAnswer(t *testing.T) {
	runtime, out, failures := steeringRuntime(t)
	err := steerAndAnswer(t, runtime, out, func(id json.RawMessage) string {
		return `{"id":` + string(id) + `,"result":{"turnId":"turn-1"}}`
	})
	if err != nil {
		t.Fatalf("Steer() error = %v", err)
	}
	if len(*failures) != 0 {
		t.Fatalf("the run failed: %v", *failures)
	}
}

func TestARefusedSteerLeavesTheTurnRunning(t *testing.T) {
	runtime, out, failures := steeringRuntime(t)
	err := steerAndAnswer(t, runtime, out, func(id json.RawMessage) string {
		return `{"id":` + string(id) + `,"error":{"code":-32600,"message":"no active turn"}}`
	})
	if err == nil || !strings.Contains(err.Error(), "no active turn") {
		t.Fatalf("Steer() error = %v, want the refusal", err)
	}
	if len(*failures) != 0 || runtime.Completed() {
		t.Fatalf("a refused steer must not end the run: failures=%v", *failures)
	}
}

func TestSteerAfterTheTurnEnds(t *testing.T) {
	runtime, _, _ := steeringRuntime(t)
	runtime.complete("completed", nil)
	if err := runtime.Steer(context.Background(), "late"); !errors.Is(err, ErrTurnSettled) {
		t.Fatalf("Steer() error = %v, want ErrTurnSettled", err)
	}
	fresh, _, _ := steeringRuntime(t)
	fresh.turnID = ""
	if err := fresh.Steer(context.Background(), "early"); !errors.Is(err, ErrTurnNotStarted) {
		t.Fatalf("Steer() error = %v, want ErrTurnNotStarted", err)
	}
}

func TestLateSteerRefusalAfterTurnCompletion(t *testing.T) {
	runtime, out, failures := steeringRuntime(t)
	done := make(chan error, 1)
	go func() { done <- runtime.Steer(t.Context(), "check the tests") }()
	var request struct{ ID json.RawMessage }
	if err := json.Unmarshal([]byte(<-out.lines), &request); err != nil {
		t.Fatal(err)
	}
	runtime.complete("completed", nil)
	if err := <-done; !errors.Is(err, ErrTurnSettled) {
		t.Fatalf("Steer = %v", err)
	}
	runtime.HandleLine(`{"id":` + string(request.ID) + `,"error":{"code":-32600,"message":"turn ended"}}`)
	if len(*failures) > 0 {
		t.Fatalf("late steer refusal failed a completed turn: %v", *failures)
	}
}
