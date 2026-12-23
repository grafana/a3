// Tests for the Grafana-local patches that read Claude Code's task progress and
// background tasks. Not in upstream github.com/grafana/a3.
package claude

import (
	"reflect"
	"testing"

	"github.com/grafana/a3/internal/providers"
)

// The records are trimmed from a Claude Code 2.1.326 stream-json run that
// started a general-purpose subagent, a Bash call with run_in_background,
// and, in the subagent, a foreground Bash call.
func TestParseReadsASubagentsProgress(t *testing.T) {
	for name, check := range map[string]struct {
		line string
		want []providers.Thread
	}{
		"latest step": {
			line: `{"type":"system","subtype":"task_progress","task_id":"aeac9f2830d89e9e9","tool_use_id":"toolu_agent","description":"Running Pause for three seconds","subagent_type":"general-purpose","usage":{"total_tokens":42394,"tool_uses":2,"duration_ms":3071},"last_tool_name":"Bash","session_id":"s1"}`,
			want: []providers.Thread{{ID: "toolu_agent", Status: "running", Progress: "Running Pause for three seconds", KnownOnly: true}},
		},
		"summary without a description": {
			line: `{"type":"system","subtype":"task_progress","task_id":"a1","tool_use_id":"toolu_agent","summary":"Comparing the two configs","session_id":"s1"}`,
			want: []providers.Thread{{ID: "toolu_agent", Status: "running", Progress: "Comparing the two configs", KnownOnly: true}},
		},
		"no text": {
			line: `{"type":"system","subtype":"task_progress","task_id":"a1","tool_use_id":"toolu_agent","usage":{"total_tokens":1},"session_id":"s1"}`,
		},
	} {
		event := Parse(check.line)
		if !reflect.DeepEqual(event.Threads, check.want) || len(event.Activities) != 0 || len(event.Text) != 0 {
			t.Errorf("%s: progress = %+v, want threads %+v", name, event, check.want)
		}
	}
}

func TestParseStartsABackgroundCommandButNotAForegroundOne(t *testing.T) {
	background := Parse(`{"type":"system","subtype":"task_started","task_id":"btirohv8z","tool_use_id":"toolu_bg","description":"Run background sleep and echo done-bg","is_backgrounded":true,"task_type":"local_bash","session_id":"s1"}`)
	want := []providers.Activity{{
		ID: "claude:background:toolu_bg", Kind: "command", Status: "running", Label: "Run background sleep and echo done-bg",
		Background: true, StartedBy: "claude:toolu_bg",
	}}
	if !reflect.DeepEqual(background.Activities, want) || len(background.Threads) != 0 {
		t.Fatalf("background task_started = %+v, want only %+v", background, want)
	}

	foreground := Parse(`{"type":"system","subtype":"task_started","task_id":"b11hhs1de","owned_by_subagent":true,"tool_use_id":"toolu_fg","description":"Pause for three seconds","is_backgrounded":false,"parent_task_id":"aeac9f2830d89e9e9","task_type":"local_bash","session_id":"s1"}`)
	if len(foreground.Activities) != 0 || len(foreground.Threads) != 0 {
		t.Fatalf("foreground task_started = %+v, want nothing: its Bash call is its row", foreground)
	}

	agent := Parse(`{"type":"system","subtype":"task_started","task_id":"a1","tool_use_id":"toolu_agent","description":"Read a.txt","is_backgrounded":true,"task_type":"local_agent","session_id":"s1"}`)
	if len(agent.Activities) != 0 || len(agent.Threads) != 1 {
		t.Fatalf("background subagent task_started = %+v, want its thread and no command", agent)
	}
}

func TestParseLeavesASubagentsNotificationToItsThread(t *testing.T) {
	done := Parse(`{"type":"system","subtype":"task_notification","task_id":"a0b","tool_use_id":"toolu_agent","status":"completed","summary":"hello","usage":{"total_tokens":42598,"tool_uses":1,"duration_ms":6011},"session_id":"s1"}`)
	if len(done.Activities) != 0 {
		t.Fatalf("subagent notification activities = %+v, want none", done.Activities)
	}
}
