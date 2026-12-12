// Tests for the Grafana-local subagent patches to the Codex app-server runtime: a
// subagent's title and its end. Not in upstream github.com/grafana/a3.
package codexapp

import (
	"bytes"
	"reflect"
	"testing"
)

// The lines are trimmed from a Codex 0.169 app-server run that spawned one
// subagent with multi_agent_v2 tools.
func TestASubagentKeepsItsTitleAndEndsOnce(t *testing.T) {
	var threads []Thread
	var activities []Activity
	runtime := New(&bytes.Buffer{}, Config{}, Callbacks{
		Thread:   func(event Thread) { threads = append(threads, event) },
		Activity: func(event Activity) { activities = append(activities, event) },
	})
	for _, line := range []string{
		`{"method":"thread/started","params":{"thread":{"id":"root"}}}`,
		`{"method":"item/started","params":{"item":{"type":"subAgentActivity","id":"call_1","kind":"started","agentThreadId":"child","agentPath":"/root/read_first_word"},"threadId":"root"}}`,
		`{"method":"item/completed","params":{"item":{"type":"subAgentActivity","id":"call_1","kind":"started","agentThreadId":"child","agentPath":"/root/read_first_word"},"threadId":"root"}}`,
		`{"method":"turn/completed","params":{"threadId":"child","turn":{"status":"completed"}}}`,
		`{"method":"item/started","params":{"item":{"type":"subAgentActivity","id":"subagent-completed-1","kind":"completed","agentThreadId":"child","agentPath":"/root/read_first_word"},"threadId":"root"}}`,
	} {
		runtime.HandleLine(line)
	}
	want := []Thread{
		{ID: "child", Status: "running", Title: "read_first_word"},
		{ID: "child", Status: "completed", Title: "read_first_word"},
	}
	if !reflect.DeepEqual(threads, want) {
		t.Fatalf("threads = %+v, want %+v", threads, want)
	}
	if len(activities) == 0 || activities[0].Label != "read_first_word" {
		t.Fatalf("activities = %+v, want the agent's name as the label", activities)
	}
}

func TestASubagentNicknameNamesItsThread(t *testing.T) {
	var threads []Thread
	runtime := New(&bytes.Buffer{}, Config{}, Callbacks{Thread: func(event Thread) { threads = append(threads, event) }})
	runtime.HandleLine(`{"method":"thread/started","params":{"thread":{"id":"root"}}}`)
	runtime.HandleLine(`{"method":"item/started","params":{"item":{"type":"subAgentActivity","id":"call_1","kind":"interrupted","agentThreadId":"child","agentNickname":"Ada","agentPath":"/root/x"},"threadId":"root"}}`)
	want := []Thread{{ID: "child", Status: "stopped", Title: "Ada"}}
	if !reflect.DeepEqual(threads, want) {
		t.Fatalf("threads = %+v, want %+v", threads, want)
	}
}
