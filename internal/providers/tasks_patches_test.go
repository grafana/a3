package providers

import (
	"strings"
	"testing"
)

func TestTaskListActivity(t *testing.T) {
	steps := []TaskStep{{Text: " Read the code ", Status: TaskCompleted}, {Text: "Fix the bug", Status: TaskRunning}, {Text: "", Status: TaskPending}, {Text: "Run the tests", Status: TaskPending}}
	activity, ok := TaskListActivity("tasks", "completed", steps)
	if !ok {
		t.Fatal("a list with steps is a tasks activity")
	}
	if activity.Kind != TaskListKind || activity.ID != "tasks" || activity.Label != "Fix the bug" {
		t.Fatalf("got %+v", activity)
	}
	want := `[{"text":"Read the code","status":"completed"},{"text":"Fix the bug","status":"running"},{"text":"Run the tests","status":"pending"}]`
	if activity.Detail != want {
		t.Fatalf("detail = %s", activity.Detail)
	}
	if _, ok := TaskListActivity("tasks", "completed", nil); ok {
		t.Fatal("an empty list is no activity")
	}
	done, _ := TaskListActivity("tasks", "completed", []TaskStep{{Text: "Ship", Status: TaskCompleted}})
	if done.Label != "All tasks done" {
		t.Fatalf("label = %q", done.Label)
	}
	long, _ := TaskListActivity("tasks", "completed", []TaskStep{{Text: strings.Repeat("é", 300), Status: TaskPending}})
	if !strings.Contains(long.Detail, "…") {
		t.Fatal("a long step is cut")
	}
}

func TestTaskStatus(t *testing.T) {
	for in, want := range map[string]string{"completed": TaskCompleted, "in_progress": TaskRunning, "inProgress": TaskRunning, "pending": TaskPending, "": TaskPending} {
		if got, ok := TaskStatus(in); !ok || got != want {
			t.Fatalf("TaskStatus(%q) = %q, %v", in, got, ok)
		}
	}
	if _, ok := TaskStatus("cancelled"); ok {
		t.Fatal("a cancelled step is dropped")
	}
}
