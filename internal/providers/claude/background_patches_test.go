// Tests for the Grafana-local background task patch. Not in upstream
// github.com/grafana/a3.
package claude

import (
	"sync/atomic"
	"testing"

	"github.com/grafana/a3/internal/providers"
)

func backgroundTasks(ids ...string) string {
	tasks := ""
	for i, id := range ids {
		if i > 0 {
			tasks += ","
		}
		tasks += `{"task_id":"` + id + `","task_type":"local_bash"}`
	}
	return `{"type":"system","subtype":"background_tasks_changed","tasks":[` + tasks + `],"session_id":"s1"}`
}

// A command that Claude Code moved to the background after its timeout keeps
// the input open after the result, so a message the user sends then gets its
// own reply; the input closes when the last background task ends.
func TestBackgroundTasksKeepTheInputOpenForANewMessage(t *testing.T) {
	runtime, stdin, prompt := claudeTurn(t, true)
	var backgroundOnly atomic.Int32
	runtime.callbacks.BackgroundOnly = func() { backgroundOnly.Add(1) }

	runtime.HandleLine(backgroundTasks("bghi66g0v"))
	runtime.HandleLine(result(prompt))
	if stdin.closed.Load() || !runtime.BackgroundOnly() || backgroundOnly.Load() != 1 {
		t.Fatalf("closed=%v BackgroundOnly=%v calls=%d, want the input open while the task runs",
			stdin.closed.Load(), runtime.BackgroundOnly(), backgroundOnly.Load())
	}

	steer, done := startSteer(t, runtime, stdin)
	runtime.HandleLine(lifecycle(steer.UUID, "queued"))
	if err := steerResult(t, done); err != nil {
		t.Fatalf("Steer() after the reply ended = %v, want the message taken", err)
	}
	if runtime.BackgroundOnly() {
		t.Fatal("BackgroundOnly while Claude Code answers the new message")
	}
	runtime.HandleLine(lifecycle(steer.UUID, "started"))
	runtime.HandleLine(lifecycle(steer.UUID, "completed"))
	if runtime.BackgroundOnly() {
		t.Fatal("BackgroundOnly became true at command_lifecycle completed before the second reply's result")
	}
	runtime.HandleLine(result(steer.UUID))
	if stdin.closed.Load() || backgroundOnly.Load() != 2 {
		t.Fatalf("closed=%v calls=%d after the second reply, want the input open and a second call", stdin.closed.Load(), backgroundOnly.Load())
	}

	runtime.HandleLine(`{"type":"system","subtype":"task_notification","task_id":"bghi66g0v","status":"completed","session_id":"s1"}`)
	runtime.HandleLine(backgroundTasks())
	if !stdin.closed.Load() || runtime.BackgroundOnly() {
		t.Fatal("the input stayed open after the last background task ended")
	}
}

func TestATurnWithNoBackgroundTaskStillEndsAtItsResult(t *testing.T) {
	runtime, stdin, prompt := claudeTurn(t, true)
	var backgroundOnly atomic.Int32
	runtime.callbacks.BackgroundOnly = func() { backgroundOnly.Add(1) }

	runtime.HandleLine(backgroundTasks())
	runtime.HandleLine(result(prompt))
	if !stdin.closed.Load() || backgroundOnly.Load() != 0 {
		t.Fatalf("closed=%v calls=%d, want the input closed at the result", stdin.closed.Load(), backgroundOnly.Load())
	}
}

func TestStopClosesTheInputThatBackgroundTasksHeld(t *testing.T) {
	runtime, stdin, prompt := claudeTurn(t, true)
	runtime.HandleLine(backgroundTasks("b1"))
	runtime.HandleLine(result(prompt))
	if err := runtime.Stop(); err != nil {
		t.Fatalf("Stop() = %v", err)
	}
	if !stdin.closed.Load() {
		t.Fatal("Stop left the input open for the background task")
	}
}

// A background task that Claude Code lists after its result, while the input
// stays open for the context usage answer, makes the turn run on for it, so
// the hook fires then and a waiting message is sent.
func TestABackgroundTaskListedAfterTheResultFiresTheHook(t *testing.T) {
	runtime, stdin, prompt := claudeTurn(t, true)
	var backgroundOnly atomic.Int32
	runtime.callbacks.BackgroundOnly = func() { backgroundOnly.Add(1) }
	runtime.callbacks.ContextUsage = func(providers.ContextUsage) {}

	runtime.HandleLine(result(prompt))
	if stdin.closed.Load() || runtime.BackgroundOnly() || backgroundOnly.Load() != 0 {
		t.Fatalf("closed=%v BackgroundOnly=%v calls=%d, want the input open for the context usage answer only",
			stdin.closed.Load(), runtime.BackgroundOnly(), backgroundOnly.Load())
	}
	runtime.HandleLine(backgroundTasks("b1"))
	if !runtime.BackgroundOnly() || backgroundOnly.Load() != 1 {
		t.Fatalf("BackgroundOnly=%v calls=%d, want one call for the task listed after the result", runtime.BackgroundOnly(), backgroundOnly.Load())
	}
	// The same list again changes nothing the hook hears.
	runtime.HandleLine(backgroundTasks("b1", "b2"))
	if backgroundOnly.Load() != 1 {
		t.Fatalf("calls=%d, want no second call while the turn already runs on for background tasks", backgroundOnly.Load())
	}
}
