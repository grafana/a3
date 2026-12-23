package acp

import (
	"errors"
	"testing"
	"time"

	"github.com/grafana/a3/internal/providers"
)

func TestAntigravityGoalRequiresNativeCommand(t *testing.T) {
	for _, offered := range []bool{true, false} {
		t.Run(map[bool]string{true: "offered", false: "missing"}[offered], func(t *testing.T) {
			stdin := &recordingWriteCloser{}
			ended := make(chan Completion, 1)
			goals := make(chan *providers.Goal, 4)
			rt := NewRuntime(stdin, Config{Agent: "antigravity", Prompt: "/goal ship", GoalObjective: "ship"}, Callbacks{Goal: func(g *providers.Goal) { goals <- g }, Complete: func(c Completion) { ended <- c }})
			if err := rt.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := rt.Stop(); err != nil {
					t.Error(err)
				}
			})
			rt.HandleLine(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1,"agentCapabilities":{}}}`)
			stdin.line(1)
			if offered {
				rt.HandleLine(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"available_commands_update","availableCommands":[{"name":"goal","description":"Pursue a goal"}]}}}`)
			}
			rt.HandleLine(`{"jsonrpc":"2.0","id":2,"result":{"sessionId":"s"}}`)
			if offered {
				assertRequest(t, stdin.line(2), 3, "session/prompt", map[string]any{"sessionId": "s", "prompt": []any{map[string]any{"type": "text", "text": "/goal ship"}}})
				select {
				case goal := <-goals:
					if goal == nil || goal.Objective != "ship" || goal.Status != "active" {
						t.Fatalf("goal = %+v", goal)
					}
				case <-time.After(time.Second):
					t.Fatal("no turn goal event")
				}
				if err := rt.FinishInput(); err != nil {
					t.Fatal(err)
				}
				rt.HandleLine(`{"jsonrpc":"2.0","id":3,"result":{"stopReason":"end_turn"}}`)
			}
			select {
			case completion := <-ended:
				if offered && completion.Err != nil {
					t.Fatal(completion.Err)
				}
				if !offered && !errors.Is(completion.Err, providers.ErrNativeGoalsUnsupported) {
					t.Fatalf("missing native command error = %v", completion.Err)
				}
			case <-time.After(time.Second):
				t.Fatal("goal command did not settle")
			}
			if offered {
				select {
				case goal := <-goals:
					if goal != nil {
						t.Fatal("turn-scoped goal remained after turn")
					}
				case <-time.After(time.Second):
					t.Fatal("no goal end event")
				}
			} else if line := stdin.lineNow(2); line != "" {
				t.Fatalf("unsupported command was sent: %s", line)
			}
		})
	}
}
