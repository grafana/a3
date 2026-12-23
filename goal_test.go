package a3

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestGoalValidationBeforeLaunch(t *testing.T) {
	tests := []struct {
		name        string
		req         Request
		unsupported bool
	}{
		{"unsupported", Request{Provider: Pi, Goal: &GoalAction{Kind: GoalSet, Objective: "work"}}, true},
		{"claude pause", Request{Provider: Claude, Goal: &GoalAction{Kind: GoalPause}, Continuation: "session"}, true},
		{"antigravity clear", Request{Provider: Antigravity, Goal: &GoalAction{Kind: GoalClear}, Continuation: "session"}, true},
		{"blank", Request{Provider: Codex, Goal: &GoalAction{Kind: GoalSet, Objective: "  "}}, false},
		{"too long", Request{Provider: Codex, Goal: &GoalAction{Kind: GoalSet, Objective: strings.Repeat("界", 4001)}}, false},
		{"needs session", Request{Provider: Codex, Goal: &GoalAction{Kind: GoalPause}}, false},
		{"prompt conflict", Request{Provider: Claude, Prompt: "other", Goal: &GoalAction{Kind: GoalSet, Objective: "work"}}, false},
		{"control content", Request{Provider: Codex, Continuation: "s", Prompt: "other", Goal: &GoalAction{Kind: GoalClear}}, false},
		{"unknown action", Request{Provider: Codex, Goal: &GoalAction{Kind: "other"}}, false},
	}
	c := New()
	defer func() {
		if err := c.Close(); err != nil {
			t.Error(err)
		}
	}()
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.req.CommandPath = "/does/not/exist"
			_, err := c.Start(context.Background(), tt.req)
			if err == nil || strings.Contains(err.Error(), "/does/not/exist") {
				t.Fatalf("expected validation before launch, got %v", err)
			}
			if tt.unsupported && !errors.Is(err, ErrNativeGoalsUnsupported) {
				t.Fatalf("error = %v", err)
			}
		})
	}
}

func TestGoalSnapshotsAreOwned(t *testing.T) {
	budget := int64(123)
	req := Request{Goal: &GoalAction{Kind: GoalSet, Objective: "work"}, InitialGoal: &Goal{Objective: "old", TokenBudget: &budget}}
	cp := requestSnapshot(req)
	req.Goal.Objective = "changed"
	*req.InitialGoal.TokenBudget = 456
	if cp.Goal.Objective != "work" || *cp.InitialGoal.TokenBudget != 123 {
		t.Fatal("request aliases caller goal state")
	}
	event := GoalEvent{Goal: cp.InitialGoal}
	clone := cloneStreamEvent(event).(GoalEvent)
	*clone.Goal.TokenBudget = 789
	if *event.Goal.TokenBudget != 123 {
		t.Fatal("subscriber aliases retained goal")
	}
}

func TestGoalCodexIdleControlProjectsOwnedSnapshots(t *testing.T) {
	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer func() {
		if err := cleanup(); err != nil {
			t.Error(err)
		}
	}()
	run, err := client.Start(t.Context(), Request{Provider: Codex, Continuation: "root", Goal: &GoalAction{Kind: GoalGet}})
	if err != nil {
		t.Fatal(err)
	}
	p := fake.waitForProcess(t)
	waitForRPCCommands(t, p.stdin, 1)
	p.stdout.WriteString(`{"id":1,"result":{}}` + "\n")
	waitForRPCCommands(t, p.stdin, 3)
	p.stdout.WriteString(`{"id":2,"result":{"thread":{"id":"root"}}}` + "\n")
	commands := waitForRPCCommands(t, p.stdin, 4)
	query := commands[3]
	if query["method"] != "thread/goal/get" {
		t.Fatalf("idle operation = %v", query)
	}
	p.stdout.WriteString(fmt.Sprintf(`{"id":%.0f,"result":{"goal":{"objective":"ship","status":"paused","tokenBudget":123}}}`+"\n", query["id"]))
	p.waitForSignal(t, syscall.SIGTERM)
	p.finish(nil)
	result, err := run.Wait(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if result.Message != "" || result.Continuation != "root" {
		t.Fatalf("idle control result = %+v", result)
	}
	for i := 0; i < 2; i++ {
		var goals []*Goal
		for raw := range run.Stream(t.Context()) {
			if event, ok := raw.(GoalEvent); ok {
				goals = append(goals, event.Goal)
			}
		}
		if len(goals) != 1 || goals[0] == nil || goals[0].Objective != "ship" || *goals[0].TokenBudget != 123 {
			t.Fatalf("stream %d goal = %+v", i, goals)
		}
		*goals[0].TokenBudget = 456
	}
	if _, err := run.ControlGoal(t.Context(), GoalAction{Kind: GoalGet}); err == nil {
		t.Fatal("finished conversation accepted a goal RPC")
	}
}

func TestGoalControlReturnsWhenNativeProcessExits(t *testing.T) {
	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer func() {
		if err := cleanup(); err != nil {
			t.Error(err)
		}
	}()
	run, err := client.Start(t.Context(), Request{Provider: Codex, Prompt: "work"})
	if err != nil {
		t.Fatal(err)
	}
	p := fake.waitForProcess(t)
	waitForRPCCommands(t, p.stdin, 1)
	p.stdout.WriteString(`{"id":1,"result":{}}` + "\n")
	waitForRPCCommands(t, p.stdin, 3)
	p.stdout.WriteString(`{"id":2,"result":{"thread":{"id":"root"}}}` + "\n")
	waitForRPCCommands(t, p.stdin, 4)
	done := make(chan error, 1)
	go func() { _, err := run.ControlGoal(context.Background(), GoalAction{Kind: GoalGet}); done <- err }()
	commands := waitForRPCCommands(t, p.stdin, 5)
	if commands[4]["method"] != "thread/goal/get" {
		t.Fatal(commands[4])
	}
	p.finish(errors.New("process exited"))
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("goal RPC succeeded after process exit")
		}
	case <-time.After(time.Second):
		t.Fatal("goal RPC leaked after process exit")
	}
	if _, err := run.Wait(t.Context()); err == nil {
		t.Fatal("unexpected native EOF succeeded")
	}
}

func TestGoalClaudeResumedWireUsesSeedOnlyForTracking(t *testing.T) {
	fake := newFakeRunner()
	client, cleanup := newTestClient(withProcessRunner(fake))
	defer func() {
		if err := cleanup(); err != nil {
			t.Error(err)
		}
	}()
	seed := &Goal{Objective: "ship", Status: "active", Checks: 2}
	run, err := client.Start(t.Context(), Request{Provider: Claude, Continuation: "session", Prompt: "continue", InitialGoal: seed})
	if err != nil {
		t.Fatal(err)
	}
	seed.Objective = "caller changed"
	p := fake.waitForProcess(t)
	waitForRPCCommands(t, p.stdin, 1)
	p.stdout.WriteString(`{"type":"control_response","response":{"subtype":"success","request_id":"a3-initialize","response":{}}}` + "\n")
	commands := waitForRPCCommands(t, p.stdin, 2)
	if strings.Contains(p.stdin.String(), `"Checks"`) || strings.Contains(p.stdin.String(), `"ship"`) {
		t.Fatalf("caller seed leaked to provider: %v", commands)
	}
	if err := run.Input().Close(); err != nil {
		t.Fatal(err)
	}
	p.stdout.WriteString(`{"type":"user","isSynthetic":true,"message":{"content":"Stop hook feedback:\n[ship]: Tests still fail"}}` + "\n")
	p.stdout.WriteString(`{"type":"assistant","message":{"model":"claude","content":[{"type":"text","text":"fixed"}]}}` + "\n")
	p.stdout.WriteString(`{"type":"result","subtype":"success","is_error":false}` + "\n")
	waitForRPCCommands(t, p.stdin, 3)
	p.stdout.WriteString(`{"type":"control_response","response":{"subtype":"success","request_id":"a3-context-usage","response":{}}}` + "\n")
	waitForClosedStdin(t, p.stdin)
	p.finish(nil)
	if _, err := run.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	var goals []*Goal
	for raw := range run.Stream(t.Context()) {
		if event, ok := raw.(GoalEvent); ok {
			goals = append(goals, event.Goal)
		}
	}
	if len(goals) != 2 || goals[0].Checks != 3 || goals[0].LastCheck != "Tests still fail" || goals[1].Status != "complete" {
		t.Fatalf("native resumed events = %+v", goals)
	}
}

func TestGoalOperationsAreRejectedForExactCommands(t *testing.T) {
	client := New()
	defer func() {
		if err := client.Close(); err != nil {
			t.Error(err)
		}
	}()
	_, err := client.StartCommand(t.Context(), Request{Provider: Codex, Goal: &GoalAction{Kind: GoalSet, Objective: "work"}}, CommandSpec{Path: "/does/not/exist"})
	if !errors.Is(err, ErrNativeGoalsUnsupported) {
		t.Fatalf("exact command goal = %v", err)
	}
}
