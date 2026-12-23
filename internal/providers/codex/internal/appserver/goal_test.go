package codexapp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/grafana/a3/internal/providers"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// Native goal continuation belongs to Codex: a3 must not terminate its process
// between the completed turn and Codex's next turn/started notification.
func TestNativeGoalKeepsProviderContinuationAlive(t *testing.T) {
	var wire bytes.Buffer
	rt := New(&wire, Config{Prompt: "work"}, Callbacks{})
	if err := rt.Start(); err != nil {
		t.Fatal(err)
	}
	rt.HandleLine(`{"id":1,"result":{}}`)
	rt.HandleLine(`{"id":2,"result":{"thread":{"id":"root"}}}`)
	rt.HandleLine(`{"id":3,"result":{"turn":{"id":"first"}}}`)
	rt.HandleLine(`{"method":"thread/goal/updated","params":{"threadId":"root","goal":{"objective":"finish","status":"active"}}}`)
	rt.HandleLine(`{"method":"turn/completed","params":{"threadId":"root","turn":{"id":"first","status":"completed"}}}`)
	if rt.Completed() {
		t.Fatal("runtime settled while Codex's native goal was still active")
	}
	rt.HandleLine(`{"method":"turn/started","params":{"threadId":"root","turn":{"id":"second"}}}`)
	rt.mu.Lock()
	turn := rt.turnID
	rt.mu.Unlock()
	if turn != "second" {
		t.Fatalf("turn = %q, want provider continuation second", turn)
	}
	rt.HandleLine(`{"method":"thread/goal/updated","params":{"threadId":"root","goal":{"objective":"finish","status":"complete"}}}`)
	rt.HandleLine(`{"method":"turn/completed","params":{"threadId":"root","turn":{"id":"second","status":"completed"}}}`)
	if !rt.Completed() {
		t.Fatal("runtime did not settle after final native turn")
	}
}

func TestSteerDuringNativeGoalContinuation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rt, wire := startedGoalRuntime(t, Config{Prompt: "work"}, Callbacks{})
		start := nextGoalRPC(t, wire, "turn/start")
		replyGoalRPC(rt, start, `{"turn":{"id":"first"}}`)
		rt.HandleLine(`{"method":"thread/goal/updated","params":{"threadId":"root","goal":{"objective":"finish","status":"active"}}}`)
		rt.HandleLine(`{"method":"turn/completed","params":{"threadId":"root","turn":{"id":"first","status":"completed"}}}`)
		done := make(chan error, 1)
		go func() { done <- rt.Steer(t.Context(), "check the tests") }()
		synctest.Wait()
		rt.HandleLine(`{"method":"turn/started","params":{"threadId":"root","turn":{"id":"second"}}}`)
		steer := nextGoalRPC(t, wire, "turn/steer")
		if id := steer["params"].(map[string]any)["expectedTurnId"]; id != "second" {
			t.Fatalf("steered turn %v, want second", id)
		}
		replyGoalRPC(rt, steer, `{}`)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	})
}

type goalWire struct{ lines chan map[string]any }

func (w *goalWire) Write(p []byte) (int, error) {
	var message map[string]any
	if err := json.Unmarshal(p, &message); err != nil {
		return 0, err
	}
	w.lines <- message
	return len(p), nil
}
func nextGoalRPC(t *testing.T, w *goalWire, method string) map[string]any {
	t.Helper()
	select {
	case msg := <-w.lines:
		if msg["method"] != method {
			t.Fatalf("method = %v, want %s", msg, method)
		}
		return msg
	case <-time.After(time.Second):
		t.Fatalf("no %s request", method)
		return nil
	}
}
func replyGoalRPC(rt *Runtime, msg map[string]any, result string) {
	rt.HandleLine(fmt.Sprintf(`{"id":%.0f,"result":%s}`, msg["id"], result))
}
func startedGoalRuntime(t *testing.T, config Config, callbacks Callbacks) (*Runtime, *goalWire) {
	t.Helper()
	wire := &goalWire{lines: make(chan map[string]any, 32)}
	rt := New(wire, config, callbacks)
	t.Cleanup(rt.EndGoals)
	if err := rt.Start(); err != nil {
		t.Fatal(err)
	}
	nextGoalRPC(t, wire, "initialize")
	rt.HandleLine(`{"id":1,"result":{}}`)
	nextGoalRPC(t, wire, "initialized")
	if config.Conversation != "" {
		nextGoalRPC(t, wire, "thread/resume")
	} else {
		nextGoalRPC(t, wire, "thread/start")
	}
	rt.HandleLine(`{"id":2,"result":{"thread":{"id":"root"}}}`)
	return rt, wire
}
func TestNativeGoalSetStagesAndActivationRace(t *testing.T) {
	rt, wire := startedGoalRuntime(t, Config{Conversation: "root", Goal: &providers.GoalAction{Kind: "set", Objective: "ship"}}, Callbacks{})
	clear := nextGoalRPC(t, wire, "thread/goal/clear")
	replyGoalRPC(rt, clear, `{}`)
	paused := nextGoalRPC(t, wire, "thread/goal/set")
	params := paused["params"].(map[string]any)
	if params["objective"] != "ship" || params["status"] != "paused" {
		t.Fatalf("initial set = %v", params)
	}
	replyGoalRPC(rt, paused, `{"goal":{"objective":"ship","status":"paused"}}`)
	nextGoalRPC(t, wire, "turn/start")
	rt.HandleLine(`{"id":3,"result":{"turn":{"id":"first"}}}`)
	activate := nextGoalRPC(t, wire, "thread/goal/set")
	// Native completion can beat the activation response.
	rt.HandleLine(`{"method":"turn/completed","params":{"threadId":"root","turn":{"id":"first","status":"completed"}}}`)
	if rt.Completed() {
		t.Fatal("settled while native goal activation was in flight")
	}
	replyGoalRPC(rt, activate, `{"goal":{"objective":"ship","status":"active"}}`)
	rt.HandleLine(`{"method":"turn/started","params":{"threadId":"root","turn":{"id":"second"}}}`)
	rt.HandleLine(`{"method":"thread/goal/cleared","params":{"threadId":"root"}}`)
	if rt.Completed() {
		t.Fatal("clearing a goal ended its still-running native turn")
	}
	rt.HandleLine(`{"method":"turn/completed","params":{"threadId":"root","turn":{"id":"second","status":"completed"}}}`)
	if !rt.Completed() {
		t.Fatal("final turn did not settle")
	}
}

func TestNativeGoalIdleControlsDoNotStartTurns(t *testing.T) {
	for _, kind := range []string{"get", "pause", "clear"} {
		t.Run(kind, func(t *testing.T) {
			var state *providers.Goal
			rt, wire := startedGoalRuntime(t, Config{Conversation: "root", Goal: &providers.GoalAction{Kind: kind}}, Callbacks{Goal: func(goal *providers.Goal) { state = goal }})
			method := "thread/goal/" + kind
			if kind == "pause" {
				method = "thread/goal/set"
			}
			msg := nextGoalRPC(t, wire, method)
			result := `{"goal":{"objective":"ship","status":"paused"}}`
			if kind == "clear" {
				result = `{}`
			}
			replyGoalRPC(rt, msg, result)
			if !rt.Completed() {
				t.Fatal("control-only operation did not finish")
			}
			if kind != "clear" && (state == nil || state.Objective != "ship") {
				t.Fatalf("state = %+v", state)
			}
			select {
			case extra := <-wire.lines:
				t.Fatalf("control started extra work: %v", extra)
			default:
			}
		})
	}
}

func TestNativeGoalResumeWaitsForTurnBeforeActivation(t *testing.T) {
	rt, wire := startedGoalRuntime(t, Config{Conversation: "root", Goal: &providers.GoalAction{Kind: "resume"}}, Callbacks{})
	nextGoalRPC(t, wire, "turn/start")
	select {
	case extra := <-wire.lines:
		t.Fatalf("activated before turn/start acknowledgement: %v", extra)
	default:
	}
	rt.HandleLine(`{"id":3,"result":{"turn":{"id":"first"}}}`)
	activate := nextGoalRPC(t, wire, "thread/goal/set")
	if activate["params"].(map[string]any)["status"] != "active" {
		t.Fatal(activate)
	}
}

func TestNativeGoalLiveCancellationLateReplyAndExit(t *testing.T) {
	rt, wire := startedGoalRuntime(t, Config{Prompt: "work"}, Callbacks{})
	nextGoalRPC(t, wire, "turn/start")
	rt.HandleLine(`{"id":3,"result":{"turn":{"id":"first"}}}`)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { _, err := rt.ControlGoal(ctx, providers.GoalAction{Kind: "get"}); done <- err }()
	get := nextGoalRPC(t, wire, "thread/goal/get")
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel = %v", err)
	}
	rt.HandleLine(fmt.Sprintf(`{"id":%.0f,"error":{"code":-32601,"message":"unsupported"}}`, get["id"]))
	if rt.Completed() {
		t.Fatal("late cancelled reply failed the running turn")
	}
	go func() {
		_, err := rt.ControlGoal(context.Background(), providers.GoalAction{Kind: "pause"})
		done <- err
	}()
	nextGoalRPC(t, wire, "thread/goal/set")
	rt.EndGoals()
	select {
	case err := <-done:
		if !errors.Is(err, ErrTurnSettled) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("process exit leaked goal waiter")
	}
}

func TestNativeGoalUnsupportedAndMalformedResults(t *testing.T) {
	for _, result := range []string{
		`"error":{"code":-32601,"message":"Method not found"}`,
		`"error":{"code":-32600,"message":"goals feature is disabled"}`,
		`"result":{}`,
		`"result":{"goal":{"objective":"ship","status":"active","threadId":"child"}}`,
	} {
		t.Run(result, func(t *testing.T) {
			rt, wire := startedGoalRuntime(t, Config{Prompt: "work"}, Callbacks{})
			nextGoalRPC(t, wire, "turn/start")
			done := make(chan error, 1)
			go func() { _, err := rt.ControlGoal(context.Background(), providers.GoalAction{Kind: "get"}); done <- err }()
			get := nextGoalRPC(t, wire, "thread/goal/get")
			rt.HandleLine(fmt.Sprintf(`{"id":%.0f,%s}`, get["id"], result))
			err := <-done
			if err == nil {
				t.Fatal("invalid goal reply succeeded")
			}
			if strings.Contains(result, `"error"`) && !errors.Is(err, providers.ErrNativeGoalsUnsupported) {
				t.Fatalf("unsupported = %v", err)
			}
			if rt.Completed() {
				t.Fatal("live goal refusal ended normal turn")
			}
		})
	}
}

func TestNativeGoalContinuationExpiryRequiresPauseAcknowledgement(t *testing.T) {
	rt, wire := startedGoalRuntime(t, Config{Prompt: "work"}, Callbacks{})
	nextGoalRPC(t, wire, "turn/start")
	rt.HandleLine(`{"id":3,"result":{"turn":{"id":"first"}}}`)
	rt.HandleLine(`{"method":"thread/goal/updated","params":{"threadId":"root","goal":{"objective":"ship","status":"active"}}}`)
	rt.HandleLine(`{"method":"turn/completed","params":{"threadId":"root","turn":{"id":"first","status":"completed"}}}`)
	rt.mu.Lock()
	gen := rt.goalGeneration
	rt.mu.Unlock()
	rt.expireGoalTurn(gen)
	pause := nextGoalRPC(t, wire, "thread/goal/set")
	if rt.Completed() {
		t.Fatal("hold expired without acknowledged pause")
	}
	replyGoalRPC(rt, pause, `{"goal":{"objective":"ship","status":"paused"}}`)
	if !rt.Completed() {
		t.Fatal("hold did not finish after native pause")
	}
	rt.expireGoalTurn(gen)
	select {
	case extra := <-wire.lines:
		t.Fatalf("stale timer wrote after completion: %v", extra)
	default:
	}
}

func TestNativeGoalStopPausesBeforeSettlement(t *testing.T) {
	rt, wire := startedGoalRuntime(t, Config{Prompt: "work"}, Callbacks{})
	nextGoalRPC(t, wire, "turn/start")
	rt.HandleLine(`{"id":3,"result":{"turn":{"id":"first"}}}`)
	rt.HandleLine(`{"method":"thread/goal/updated","params":{"threadId":"root","goal":{"objective":"ship","status":"active"}}}`)
	done := make(chan error, 1)
	go func() { done <- rt.Stop() }()
	pause := nextGoalRPC(t, wire, "thread/goal/set")
	if rt.Completed() {
		t.Fatal("Stop settled before native pause")
	}
	replyGoalRPC(rt, pause, `{"goal":{"objective":"ship","status":"paused"}}`)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("Stop did not finish")
	}
	if !rt.Completed() {
		t.Fatal("Stop did not settle")
	}
}

func TestNativeGoalStopDuringActivationWaitsThenPauses(t *testing.T) {
	rt, wire := startedGoalRuntime(t, Config{Goal: &providers.GoalAction{Kind: "set", Objective: "ship"}}, Callbacks{})
	paused := nextGoalRPC(t, wire, "thread/goal/set")
	replyGoalRPC(rt, paused, `{"goal":{"objective":"ship","status":"paused"}}`)
	nextGoalRPC(t, wire, "turn/start")
	rt.HandleLine(`{"id":3,"result":{"turn":{"id":"first"}}}`)
	activate := nextGoalRPC(t, wire, "thread/goal/set")
	done := make(chan error, 1)
	go func() { done <- rt.Stop() }()
	select {
	case err := <-done:
		t.Fatalf("Stop raced pending activation and returned %v", err)
	case <-time.After(10 * time.Millisecond):
	}
	replyGoalRPC(rt, activate, `{"goal":{"objective":"ship","status":"active"}}`)
	// Interrupt may also request a pause, but Stop must acknowledge a final pause
	// after the pending activation, rather than leave an active persisted goal.
	for {
		pause := nextGoalRPC(t, wire, "thread/goal/set")
		replyGoalRPC(rt, pause, `{"goal":{"objective":"ship","status":"paused"}}`)
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
			return
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func TestNativeGoalExitDisallowsFurtherRPCsAndNotifications(t *testing.T) {
	updates := 0
	rt, wire := startedGoalRuntime(t, Config{Prompt: "work"}, Callbacks{Goal: func(*providers.Goal) { updates++ }})
	nextGoalRPC(t, wire, "turn/start")
	rt.EndGoals()
	rt.HandleLine(`{"method":"thread/goal/updated","params":{"threadId":"root","goal":{"objective":"late","status":"active"}}}`)
	if updates != 0 {
		t.Fatal("exited runtime accepted a late goal notification")
	}
	if _, err := rt.ControlGoal(context.Background(), providers.GoalAction{Kind: "get"}); !errors.Is(err, ErrTurnSettled) {
		t.Fatalf("RPC after EOF = %v", err)
	}
}

func TestStopBeforeGoalHoldExpiryInterruptsLateContinuation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		completion := make(chan Completion, 1)
		rt, wire := startedGoalRuntime(t, Config{Prompt: "work"}, Callbacks{
			Complete: func(c Completion) { completion <- c },
		})
		start := nextGoalRPC(t, wire, "turn/start")
		replyGoalRPC(rt, start, `{"turn":{"id":"first"}}`)
		rt.HandleLine(`{"method":"thread/goal/updated","params":{"threadId":"root","goal":{"objective":"finish","status":"active"}}}`)
		rt.HandleLine(`{"method":"turn/completed","params":{"threadId":"root","turn":{"id":"first","status":"completed"}}}`)

		time.Sleep(goalContinuationGrace - 100*time.Millisecond)
		done := make(chan error, 1)
		go func() { done <- rt.Stop() }()
		pause := nextGoalRPC(t, wire, "thread/goal/set")
		if status := pause["params"].(map[string]any)["status"]; status != "paused" {
			t.Fatalf("goal status = %v, want paused", status)
		}

		time.Sleep(150 * time.Millisecond)
		rt.HandleLine(`{"method":"turn/started","params":{"threadId":"root","turn":{"id":"second"}}}`)
		replyGoalRPC(rt, pause, `{"goal":{"objective":"finish","status":"paused"}}`)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if got := (<-completion).Status; got != "stopped" {
			t.Fatalf("completion = %q, want stopped", got)
		}
		interrupt := nextGoalRPC(t, wire, "turn/interrupt")
		if id := interrupt["params"].(map[string]any)["turnId"]; id != "second" {
			t.Fatalf("interrupted turn = %v, want second", id)
		}
	})
}
