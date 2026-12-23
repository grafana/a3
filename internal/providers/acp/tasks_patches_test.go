package acp

import (
	"encoding/json"
	"testing"

	acpsdk "github.com/coder/acp-go-sdk"
)

func TestPlanIsTheTaskList(t *testing.T) {
	var activities []Activity
	runtime := NewRuntime(discardWriteCloser{}, Config{}, Callbacks{
		Activity: func(event Activity) { activities = append(activities, event) },
	})
	update := acpsdk.SessionUpdate{Plan: &acpsdk.SessionUpdatePlan{Entries: []acpsdk.PlanEntry{
		{Content: "Read the code", Status: acpsdk.PlanEntryStatusCompleted},
		{Content: "Fix the bug", Status: acpsdk.PlanEntryStatusInProgress},
		{Content: "Run the tests", Status: acpsdk.PlanEntryStatusPending},
	}}}
	if err := runtime.SessionUpdate(t.Context(), acpsdk.SessionNotification{Update: update}); err != nil {
		t.Fatal(err)
	}
	if len(activities) != 1 {
		t.Fatalf("activities = %+v", activities)
	}
	got := activities[0]
	want := `[{"text":"Read the code","status":"completed"},{"text":"Fix the bug","status":"running"},{"text":"Run the tests","status":"pending"}]`
	encoded, err := json.Marshal(got.Steps)
	if err != nil {
		t.Fatal(err)
	}
	if got.Kind != "plan" || got.Label != "Read the code" || got.Status != "running" || string(encoded) != want {
		t.Fatalf("activity = %+v", got)
	}
}
