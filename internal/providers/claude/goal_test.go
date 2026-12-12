package claude

import (
	"errors"
	"testing"

	"github.com/grafana/a3/internal/providers"
)

func TestGoalNativeTranscriptAndResumedSeed(t *testing.T) {
	const feedback = `{"type":"user","isSynthetic":true,"message":{"content":"Stop hook feedback:\n[ship]: Tests still fail"}}`
	seed := &providers.Goal{Objective: "ship", Status: "active", Checks: 2}
	tracker := NewGoalTracker(seed, false)
	seed.Objective = "mutated"
	ev := tracker.Observe(feedback, providers.StreamEvent{Recognized: true})
	if ev.GoalUpdate == nil || ev.GoalUpdate.Goal.Checks != 3 || ev.GoalUpdate.Goal.LastCheck != "Tests still fail" {
		t.Fatalf("resumed feedback = %+v", ev)
	}
	fresh := NewGoalTracker(nil, false).Observe(feedback, providers.StreamEvent{Recognized: true})
	if fresh.GoalUpdate != nil {
		t.Fatal("feedback without objective state invented a goal")
	}
	tracker.Observe(`{"type":"assistant","message":{"model":"claude","content":[{"type":"text","text":"done"}]}}`, providers.StreamEvent{})
	ev = tracker.Observe(`{"type":"result","subtype":"success","is_error":false}`, providers.StreamEvent{})
	if ev.GoalUpdate == nil || ev.GoalUpdate.Goal.Status != "complete" {
		t.Fatalf("completion = %+v", ev)
	}
}

func TestGoalAcknowledgementsAndIsolation(t *testing.T) {
	tracker := NewGoalTracker(nil, false)
	for _, line := range []string{
		`{"type":"assistant","parent_tool_use_id":"child","message":{"model":"<synthetic>","content":"Goal set: child"}}`,
		`{"type":"assistant","message":{"model":"claude","content":"Goal set: quoted text"}}`,
	} {
		ev := tracker.Observe(line, Parse(line))
		if ev.GoalUpdate != nil {
			t.Fatal("non-native acknowledgement changed goal")
		}
	}
	line := `{"type":"assistant","message":{"model":"<synthetic>","content":[{"type":"text","text":"Goal set: ship"}]}}`
	ev := tracker.Observe(line, Parse(line))
	if ev.GoalUpdate == nil || ev.GoalUpdate.Goal.Objective != "ship" || len(ev.Text) != 0 {
		t.Fatalf("set = %+v", ev)
	}
	ev.GoalUpdate.Goal.Objective = "mutated subscriber"
	ev = tracker.Observe(`{"type":"assistant","message":{"model":"<synthetic>","content":"Goal active: ship (2 turns)"}}`, providers.StreamEvent{})
	if ev.GoalUpdate == nil || ev.GoalUpdate.Goal.Objective != "ship" || ev.GoalUpdate.Goal.Checks != 2 {
		t.Fatalf("status = %+v", ev)
	}
	ev = tracker.Observe(`{"type":"assistant","message":{"model":"<synthetic>","content":"Goal cleared: ship"}}`, providers.StreamEvent{})
	if ev.GoalUpdate == nil || ev.GoalUpdate.Goal != nil {
		t.Fatalf("clear = %+v", ev)
	}
}

func TestGoalDoesNotCompleteWithBackgroundOrErrors(t *testing.T) {
	for _, terminal := range []string{
		`{"type":"result","is_error":true}`,
		`{"type":"result","terminal_reason":"max_turns"}`,
	} {
		tracker := NewGoalTracker(&providers.Goal{Objective: "ship", Status: "active"}, false)
		tracker.Observe(`{"type":"assistant","message":{"model":"claude"}}`, providers.StreamEvent{})
		if ev := tracker.Observe(terminal, providers.StreamEvent{}); ev.GoalUpdate != nil {
			t.Fatalf("false completion: %+v", ev)
		}
	}
	tracker := NewGoalTracker(&providers.Goal{Objective: "ship", Status: "active"}, false)
	tracker.Observe(`{"type":"assistant","message":{"model":"claude"}}`, providers.StreamEvent{})
	tracker.Observe(`{"type":"system","subtype":"background_tasks_changed","tasks":[{}]}`, providers.StreamEvent{})
	if ev := tracker.Observe(`{"type":"result","is_error":false}`, providers.StreamEvent{}); ev.GoalUpdate != nil {
		t.Fatal("background work completed goal")
	}
	ev := tracker.Observe(`{"type":"system","subtype":"informational","content":"Goal cleared after an unrecoverable error (oops)"}`, providers.StreamEvent{})
	if ev.GoalUpdate == nil || ev.GoalUpdate.Goal != nil {
		t.Fatal("unrecoverable clear lost")
	}
}

func TestExplicitGoalFailsWhenClaudeDoesNotKnowCommand(t *testing.T) {
	line := `{"type":"result","is_error":false,"result":"Unknown skill: goal"}`
	ev := NewGoalTracker(nil, true).Observe(line, providers.StreamEvent{})
	if !errors.Is(ev.Err, providers.ErrNativeGoalsUnsupported) {
		t.Fatalf("error = %v", ev.Err)
	}
}
