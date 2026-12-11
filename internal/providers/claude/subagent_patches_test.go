// Tests for the Grafana-local subagent patches to the Claude Code parser.

package claude

import (
	"reflect"
	"testing"

	"github.com/grafana/a3/internal/providers"
)

// The records are trimmed from a Claude Code 2.1.326 stream-json run that
// started one general-purpose subagent with the Agent tool.
func TestParseAttributesASubagentToItsThread(t *testing.T) {
	started := Parse(`{"type":"system","subtype":"task_started","task_id":"a0b","tool_use_id":"toolu_agent","description":"Read a.txt first word","subagent_type":"general-purpose","task_type":"local_agent","prompt":"Read a.txt","session_id":"s1"}`)
	wantThreads := []providers.Thread{{ID: "toolu_agent", Status: "running", Title: "Read a.txt first word", Prompt: "Read a.txt"}}
	if !reflect.DeepEqual(started.Threads, wantThreads) {
		t.Fatalf("task_started threads = %+v, want %+v", started.Threads, wantThreads)
	}

	task := Parse(`{"type":"user","message":{"role":"user","content":[{"type":"text","text":"Read a.txt"}]},"parent_tool_use_id":"toolu_agent","session_id":"s1"}`)
	if len(task.Text) != 0 || len(task.Activities) != 0 {
		t.Fatalf("the task the parent gave = %+v, want no text and no activity", task)
	}

	call := Parse(`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"Reading it."},{"type":"tool_use","id":"toolu_read","name":"Read","input":{"file_path":"/w/a.txt"}}]},"parent_tool_use_id":"toolu_agent","session_id":"s1"}`)
	if len(call.Activities) != 1 || call.Activities[0].ThreadID != "toolu_agent" || call.Activities[0].Label != "/w/a.txt" {
		t.Fatalf("subagent call activities = %+v, want the Read in the subagent's thread", call.Activities)
	}
	if len(call.Text) != 1 || call.Text[0].ThreadID != "toolu_agent" || call.Text[0].ID == "agent" {
		t.Fatalf("subagent text = %+v, want it in the subagent's thread, apart from the main reply", call.Text)
	}

	result := Parse(`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_read","content":"hello"}]},"parent_tool_use_id":"toolu_agent","session_id":"s1"}`)
	if len(result.Activities) != 1 || result.Activities[0].ThreadID != "toolu_agent" || result.Activities[0].Status != "completed" {
		t.Fatalf("subagent result activities = %+v, want a completed Read in the subagent's thread", result.Activities)
	}

	done := Parse(`{"type":"system","subtype":"task_notification","task_id":"a0b","tool_use_id":"toolu_agent","status":"completed","summary":"hello","usage":{"total_tokens":42598,"tool_uses":1,"duration_ms":6011},"session_id":"s1"}`)
	if !reflect.DeepEqual(done.Threads, []providers.Thread{{ID: "toolu_agent", Status: "completed"}}) {
		t.Fatalf("task_notification threads = %+v, want the thread completed", done.Threads)
	}
	if len(done.Text) != 1 || done.Text[0].ThreadID != "toolu_agent" || done.Text[0].Text != "hello" {
		t.Fatalf("task_notification text = %+v, want the report in the subagent's thread", done.Text)
	}
}

func TestParseKeepsABackgroundCommandOutOfTheThreads(t *testing.T) {
	event := Parse(`{"type":"system","subtype":"task_started","task_id":"b1","tool_use_id":"toolu_bash","description":"npm test","task_type":"local_bash","session_id":"s1"}`)
	if len(event.Threads) != 0 {
		t.Fatalf("threads = %+v, want none for a background shell command", event.Threads)
	}
}

// The records are trimmed from Claude Code 2.1.326 stream-json runs. A shell
// command's task_notification has no task_type and no usage, and neither has
// the notification of a subagent that stop_task stopped. Parse ends the
// thread, or the background command, only if the conversation knows it, and
// adds no text: the summary is the task's description.
func TestParseEndsAnUntypedTaskOnlyAsAKnownThread(t *testing.T) {
	for name, check := range map[string]struct {
		line string
		want providers.Thread
	}{
		"background command": {
			line: `{"type":"system","subtype":"task_notification","task_id":"btiedyz2m","tool_use_id":"toolu_bg","status":"completed","output_file":"/tmp/tasks/btiedyz2m.output","summary":"Background command \"Run delayed echo in background\" completed (exit code 0)","session_id":"s1"}`,
			want: providers.Thread{ID: "toolu_bg", Status: "completed", KnownOnly: true},
		},
		"foreground command": {
			line: `{"type":"system","subtype":"task_notification","task_id":"bwfq55c3e","tool_use_id":"toolu_fg","status":"completed","output_file":"","summary":"Wait six seconds in foreground","session_id":"s1"}`,
			want: providers.Thread{ID: "toolu_fg", Status: "completed", KnownOnly: true},
		},
		"stopped subagent": {
			line: `{"type":"system","subtype":"task_notification","task_id":"afb0cf116416217e4","tool_use_id":"toolu_agent","status":"stopped","output_file":"/tmp/tasks/afb0.output","summary":"Run sleep 60 and report","session_id":"s1"}`,
			want: providers.Thread{ID: "toolu_agent", Status: "stopped", KnownOnly: true},
		},
	} {
		event := Parse(check.line)
		wantActivities := []providers.Activity{{ID: backgroundActivityPrefix + check.want.ID, Status: check.want.Status, KnownOnly: true}}
		if !reflect.DeepEqual(event.Threads, []providers.Thread{check.want}) || len(event.Text) != 0 || !reflect.DeepEqual(event.Activities, wantActivities) {
			t.Errorf("%s notification = %+v, want only %+v and a known-only end of a background command", name, event, check.want)
		}
	}
}

func TestParseEndsASubagentThatReportsSummaryIsReport(t *testing.T) {
	done := Parse(`{"type":"system","subtype":"task_notification","task_id":"a1","tool_use_id":"toolu_agent","status":"failed","summary":"","summary_is_report":false,"session_id":"s1"}`)
	if !reflect.DeepEqual(done.Threads, []providers.Thread{{ID: "toolu_agent", Status: "failed"}}) {
		t.Fatalf("task_notification threads = %+v, want the thread failed", done.Threads)
	}
}
