package providers

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"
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

func TestTaskListActivityTextRuneLimit(t *testing.T) {
	for _, test := range []struct {
		name, text, want string
	}{
		{"ascii_below", strings.Repeat("x", 199), strings.Repeat("x", 199)},
		{"ascii_exact", strings.Repeat("x", 200), strings.Repeat("x", 200)},
		{"ascii_over", strings.Repeat("x", 201), strings.Repeat("x", 199) + "…"},
		{"multibyte_below", strings.Repeat("界", 198) + "🙂", strings.Repeat("界", 198) + "🙂"},
		{"multibyte_exact", strings.Repeat("界", 199) + "🙂", strings.Repeat("界", 199) + "🙂"},
		{"multibyte_over", strings.Repeat("界", 199) + "🙂é", strings.Repeat("界", 199) + "…"},
	} {
		t.Run(test.name, func(t *testing.T) {
			activity, ok := TaskListActivity("tasks", "running", []TaskStep{{Text: test.text, Status: TaskRunning}})
			if !ok {
				t.Fatal("a task should produce an activity")
			}
			var steps []TaskStep
			if err := json.Unmarshal([]byte(activity.Detail), &steps); err != nil {
				t.Fatal(err)
			}
			if len(steps) != 1 {
				t.Fatalf("got %d steps, want one", len(steps))
			}
			if got := steps[0].Text; got != test.want || !utf8.ValidString(got) || utf8.RuneCountInString(got) > 200 {
				t.Errorf("task text has %d runes, want %d with exact bounded content", utf8.RuneCountInString(got), utf8.RuneCountInString(test.want))
			}
			if activity.Label != test.want {
				t.Error("activity label must use the bounded task text")
			}
		})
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
