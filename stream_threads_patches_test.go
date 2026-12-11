// Tests for the Grafana-local child-thread patches to the conversation stream. Not in
// upstream github.com/grafana/a3.
package a3

import (
	"reflect"
	"testing"
)

// The records are trimmed from a Claude Code 2.1.326 stream-json run in which
// stop_task stopped a subagent, and one that ran a background shell command.
// Neither task_notification has usage.
func TestClaudeUntypedTaskNotificationEndsOnlyAKnownThread(t *testing.T) {
	conversation := &Conversation{req: Request{Provider: Claude}, streamNotify: make(chan struct{})}
	for _, line := range []string{
		`{"type":"system","subtype":"task_started","task_id":"a1","tool_use_id":"toolu_agent","description":"Run sleep 60 and report","subagent_type":"general-purpose","task_type":"local_agent","prompt":"Run sleep 60","session_id":"s1"}`,
		`{"type":"system","subtype":"task_started","task_id":"b1","tool_use_id":"toolu_bash","description":"Run delayed echo","task_type":"local_bash","session_id":"s1"}`,
		`{"type":"system","subtype":"task_notification","task_id":"a1","tool_use_id":"toolu_agent","status":"stopped","output_file":"/tmp/a1.output","summary":"Run sleep 60 and report","session_id":"s1"}`,
		`{"type":"system","subtype":"task_notification","task_id":"b1","tool_use_id":"toolu_bash","status":"completed","output_file":"/tmp/b1.output","summary":"Background command completed (exit code 0)","session_id":"s1"}`,
	} {
		conversation.appendStreamFromEvent(Event{Type: EventStdout, Data: line})
	}
	conversation.settleThreads(StatusCompleted)

	var threads []ThreadEvent
	for _, event := range conversation.streamEvents {
		if thread, ok := event.(ThreadEvent); ok {
			threads = append(threads, thread)
		}
	}
	want := []ThreadEvent{
		{ID: "toolu_agent", Status: StatusRunning, Title: "Run sleep 60 and report", Prompt: "Run sleep 60"},
		{ID: "toolu_agent", Status: StatusStopped, Title: "Run sleep 60 and report", Prompt: "Run sleep 60"},
	}
	if !reflect.DeepEqual(threads, want) {
		t.Fatalf("threads = %+v, want the subagent stopped and no thread for the shell command", threads)
	}
}

// The records are trimmed from a Claude Code 2.1.326 stream-json run that
// started a subagent and a Bash call with run_in_background. The background
// command runs on after its Bash call returns, until its notification.
func TestClaudeBackgroundCommandRunsUntilItsNotification(t *testing.T) {
	conversation := &Conversation{req: Request{Provider: Claude}, streamNotify: make(chan struct{})}
	for _, line := range []string{
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_bg","name":"Bash","input":{"command":"sleep 4; echo done-bg","description":"Run background sleep and echo done-bg","run_in_background":true}}]},"parent_tool_use_id":null,"session_id":"s1"}`,
		`{"type":"system","subtype":"task_started","task_id":"btirohv8z","tool_use_id":"toolu_bg","description":"Run background sleep and echo done-bg","is_backgrounded":true,"task_type":"local_bash","session_id":"s1"}`,
		`{"type":"user","message":{"role":"user","content":[{"tool_use_id":"toolu_bg","type":"tool_result","content":"Command running in background with ID: btirohv8z."}]},"parent_tool_use_id":null,"session_id":"s1"}`,
		`{"type":"system","subtype":"task_notification","task_id":"b11hhs1de","tool_use_id":"toolu_fg","status":"completed","output_file":"","summary":"Pause for three seconds","session_id":"s1"}`,
		`{"type":"system","subtype":"task_notification","task_id":"btirohv8z","tool_use_id":"toolu_bg","status":"completed","output_file":"/tmp/btirohv8z.output","summary":"Background command \"Run background sleep and echo done-bg\" completed (exit code 0)","session_id":"s1"}`,
	} {
		conversation.appendStreamFromEvent(Event{Type: EventStdout, Data: line})
	}

	type step struct {
		ID, Status, Detail string
		Background         bool
	}
	var steps []step
	for _, event := range conversation.streamEvents {
		if activity, ok := event.(ActivityEvent); ok && activity.ID == "claude:background:toolu_bg" {
			steps = append(steps, step{ID: activity.ID, Status: string(activity.Status), Detail: activity.Detail, Background: activity.Background})
		}
	}
	want := []step{
		{ID: "claude:background:toolu_bg", Status: "running", Detail: "sleep 4; echo done-bg", Background: true},
		{ID: "claude:background:toolu_bg", Status: "completed", Detail: "sleep 4; echo done-bg", Background: true},
	}
	if !reflect.DeepEqual(steps, want) {
		t.Fatalf("background steps = %+v, want %+v", steps, want)
	}
	for _, event := range conversation.streamEvents {
		if activity, ok := event.(ActivityEvent); ok && activity.ID == "claude:background:toolu_fg" {
			t.Fatalf("a foreground command's notification added %+v", activity)
		}
	}
}

func TestClaudeSubagentProgressFollowsItsLatestStep(t *testing.T) {
	conversation := &Conversation{req: Request{Provider: Claude}, streamNotify: make(chan struct{})}
	for _, line := range []string{
		`{"type":"system","subtype":"task_progress","task_id":"a0","tool_use_id":"toolu_unknown","description":"Running a workflow","session_id":"s1"}`,
		`{"type":"system","subtype":"task_started","task_id":"aeac","tool_use_id":"toolu_agent","description":"Read a.txt and sleep","subagent_type":"general-purpose","is_backgrounded":false,"task_type":"local_agent","prompt":"Read a.txt","session_id":"s1"}`,
		`{"type":"system","subtype":"task_progress","task_id":"aeac","tool_use_id":"toolu_agent","description":"Reading a.txt","subagent_type":"general-purpose","usage":{"total_tokens":38417,"tool_uses":1,"duration_ms":2112},"last_tool_name":"Read","session_id":"s1"}`,
		`{"type":"system","subtype":"task_started","task_id":"aeac","tool_use_id":"toolu_agent","description":"Read a.txt and sleep","subagent_type":"general-purpose","task_type":"local_agent","session_id":"s1"}`,
		`{"type":"system","subtype":"task_notification","task_id":"aeac","tool_use_id":"toolu_agent","status":"completed","summary":"","usage":{"total_tokens":42698,"tool_uses":2,"duration_ms":8052},"session_id":"s1"}`,
		`{"type":"system","subtype":"task_progress","task_id":"aeac","tool_use_id":"toolu_agent","description":"Late step","session_id":"s1"}`,
	} {
		conversation.appendStreamFromEvent(Event{Type: EventStdout, Data: line})
	}

	var threads []ThreadEvent
	for _, event := range conversation.streamEvents {
		if thread, ok := event.(ThreadEvent); ok {
			threads = append(threads, thread)
		}
	}
	want := []ThreadEvent{
		{ID: "toolu_agent", Status: StatusRunning, Title: "Read a.txt and sleep", Prompt: "Read a.txt"},
		{ID: "toolu_agent", Status: StatusRunning, Title: "Read a.txt and sleep", Prompt: "Read a.txt", Progress: "Reading a.txt"},
		{ID: "toolu_agent", Status: StatusCompleted, Title: "Read a.txt and sleep", Prompt: "Read a.txt"},
	}
	if !reflect.DeepEqual(threads, want) {
		t.Fatalf("threads = %+v, want %+v: progress of an unknown task starts no thread, a repeated start keeps the progress, the end clears it, and a late progress does not reopen it", threads, want)
	}
}
