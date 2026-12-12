package claude

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/grafana/a3/internal/providers"
)

func TestTodoWriteIsTheTaskList(t *testing.T) {
	input := map[string]any{"todos": []any{
		map[string]any{"content": "Read the code", "status": "completed", "activeForm": "Reading the code"},
		map[string]any{"content": "Fix the bug", "status": "in_progress", "activeForm": "Fixing the bug"},
		map[string]any{"content": "Run the tests", "status": "pending", "activeForm": "Running the tests"},
	}}
	activity := toolActivity("claude:tool-1", "TodoWrite", input, "running")
	if activity.Kind != providers.TaskListKind || activity.ID != "claude:tool-1" || activity.Status != "running" || activity.Label != "Fix the bug" {
		t.Fatalf("got %+v", activity)
	}
	want := `[{"text":"Read the code","status":"completed"},{"text":"Fix the bug","status":"running"},{"text":"Run the tests","status":"pending"}]`
	if activity.Detail != want {
		t.Fatalf("detail = %s", activity.Detail)
	}
	start := toolActivity("claude:tool-1", "TodoWrite", nil, "running")
	if start.Kind != providers.TaskListKind || start.Detail != "" {
		t.Fatalf("the stream's start = %+v", start)
	}
}

// The records are trimmed from a Claude Code 2.1.326 run.
func TestATaskToolAddsTheSavedTaskList(t *testing.T) {
	t.Setenv("CLAUDE_CODE_TASK_LIST_ID", "")
	config := t.TempDir()
	dir := filepath.Join(config, "tasks", "session-1")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, task := range map[string]string{
		"1.json":  `{"id":"1","subject":"Read the code","status":"completed"}`,
		"2.json":  `{"id":"2","subject":"Fix the bug","status":"in_progress"}`,
		"10.json": `{"id":"10","subject":"Run the tests","status":"pending"}`,
		"3.json":  `{"id":"3","subject":"Internal","status":"pending","metadata":{"_internal":true}}`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(task), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	list := NewTaskList([]string{"CLAUDE_CONFIG_DIR=" + config})
	use := list.Observe(Parse(`{"type":"assistant","session_id":"session-1","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_1","name":"TaskUpdate","input":{"taskId":"2","status":"in_progress"}}]}}`))
	if len(use.Activities) != 1 || use.Activities[0].Kind != providers.TaskListKind || use.Activities[0].Detail != "" {
		t.Fatalf("the call = %+v", use.Activities)
	}
	result := list.Observe(Parse(`{"type":"user","session_id":"session-1","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"Updated task #2 status"}]},"tool_use_result":{"success":true,"taskId":"2"}}`))
	if len(result.Activities) != 2 {
		t.Fatalf("activities = %+v", result.Activities)
	}
	tasks := result.Activities[1]
	want := `[{"text":"Read the code","status":"completed"},{"text":"Fix the bug","status":"running"},{"text":"Run the tests","status":"pending"}]`
	if tasks.ID != "claude:tasks" || tasks.Label != "Fix the bug" || tasks.Detail != want {
		t.Fatalf("tasks = %+v", tasks)
	}
	list.Observe(Parse(`{"type":"assistant","session_id":"session-1","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_2","name":"TaskUpdate","input":{"taskId":"9"}}]}}`))
	failed := list.Observe(Parse(`{"type":"user","session_id":"session-1","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_2","is_error":true,"content":"Task not found"}]}}`))
	if len(failed.Activities) != 1 {
		t.Fatalf("a failed call adds no list: %+v", failed.Activities)
	}
}
