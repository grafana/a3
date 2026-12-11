// Tests for the Grafana-local task list patch to the Codex app-server runtime. Not in
// upstream github.com/grafana/a3.
package codexapp

import (
	"bytes"
	"testing"
)

func TestAPlanUpdateIsTheTaskList(t *testing.T) {
	var activities []Activity
	runtime := New(&bytes.Buffer{}, Config{}, Callbacks{Activity: func(event Activity) { activities = append(activities, event) }})
	runtime.HandleLine(`{"method":"thread/started","params":{"thread":{"id":"root"}}}`)
	runtime.HandleLine(`{"method":"turn/plan/updated","params":{"threadId":"root","turnId":"turn-1","explanation":null,"plan":[{"step":"Read the code","status":"completed"},{"step":"Fix the bug","status":"inProgress"},{"step":"Run the tests","status":"pending"}]}}`)
	if len(activities) != 1 {
		t.Fatalf("activities = %+v", activities)
	}
	got := activities[0]
	want := `[{"text":"Read the code","status":"completed"},{"text":"Fix the bug","status":"running"},{"text":"Run the tests","status":"pending"}]`
	if got.ID != "tasks:turn-1" || got.Kind != "tasks" || got.Label != "Fix the bug" || got.Detail != want {
		t.Fatalf("activity = %+v", got)
	}
}
