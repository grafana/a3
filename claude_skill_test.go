package a3

import (
	"encoding/json"
	"io"
	"reflect"
	"sync"
	"testing"

	"github.com/grafana/a3/pkg/claude"
)

func TestClaudeSkillCommandReachesOnlyTheInitialMessage(t *testing.T) {
	fake := newFakeRunner()
	client := New(withProcessRunner(fake))
	t.Cleanup(func() {
		if err := client.Close(); err != nil {
			t.Error(err)
		}
	})
	run, err := client.Start(t.Context(), Request{Provider: Claude, Prompt: "review this", Claude: claude.Options{SkillCommand: "/review the diff"}})
	if err != nil {
		t.Fatal(err)
	}
	process := fake.waitForProcess(t)
	finish := sync.OnceFunc(func() { process.finish(nil) })
	defer finish()
	waitForRPCCommands(t, process.stdin, 1)
	process.stdout.WriteString(`{"type":"control_response","response":{"subtype":"success","request_id":"a3-initialize"}}` + "\n")
	commands := waitForRPCCommands(t, process.stdin, 2)
	data, err := json.Marshal(commands[1]["message"])
	if err != nil {
		t.Fatal(err)
	}
	var message struct{ Content []struct{ Type, Text string } }
	if err := json.Unmarshal(data, &message); err != nil {
		t.Fatal(err)
	}
	want := []struct{ Type, Text string }{{"text", "review this"}, {"text", "/review the diff"}}
	if !reflect.DeepEqual(message.Content, want) {
		t.Fatalf("content = %#v, want %#v", message.Content, want)
	}
	if _, err := io.WriteString(run.Input(), "continue"); err != nil {
		t.Fatal(err)
	}
	commands = waitForRPCCommands(t, process.stdin, 3)
	data, err = json.Marshal(commands[2]["message"])
	if err != nil {
		t.Fatal(err)
	}
	var followup struct{ Content string }
	if err := json.Unmarshal(data, &followup); err != nil {
		t.Fatal(err)
	}
	if followup.Content != "continue" {
		t.Fatalf("follow-up = %q", followup.Content)
	}
	for range 2 {
		process.stdout.WriteString(`{"type":"result","subtype":"success","result":"done"}` + "\n")
	}
	finish()
	if _, err := run.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}

}

func TestNonTurnOperationsDropClaudeSkillCommands(t *testing.T) {
	client := New()
	t.Cleanup(func() {
		if err := client.Close(); err != nil {
			t.Error(err)
		}
	})
	req := client.operationRequest("DescribeSession", Request{Provider: Claude, Claude: claude.Options{SkillCommand: "/release"}})
	if req.Claude.SkillCommand != "" {
		t.Fatal("non-turn operation retained a skill invocation")
	}
}
