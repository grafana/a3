package a3

import "testing"

func TestMCPActivityReplayPreservesIdentity(t *testing.T) {
	c := &Conversation{req: Request{Provider: Claude}, streamNotify: make(chan struct{})}
	c.appendStreamFromEvent(Event{Type: EventStdout, Data: `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"a","name":"mcp__test__search"}]}}`})
	c.appendStreamFromEvent(Event{Type: EventStdout, Data: `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"a","content":"ok"}]}}`})
	c.closeStream()
	for range 2 {
		var n int
		for e := range c.Stream(t.Context()) {
			v, ok := e.(ActivityEvent)
			if !ok {
				continue
			}
			if v.MCP == nil || v.MCP.Server != "test" || v.MCP.Tool != "search" {
				t.Fatalf("activity = %+v, MCP = %+v", v, v.MCP)
			}
			v.MCP.Server = "subscriber copy"
			n++
		}
		if n != 2 {
			t.Fatalf("got %d activity events", n)
		}
	}
}
