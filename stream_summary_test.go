package a3

import (
	"strings"
	"testing"
)

// Claude Code continues a turn after each subagent's report, and the result
// of a continuation repeats every message since the last result, joined with
// other line breaks than the stream has. The reply must keep each message
// once.
func TestClaudeContinuedTurnSummaryIsNotAppendedAgain(t *testing.T) {
	conversation := &Conversation{req: Request{Provider: Claude}, streamNotify: make(chan struct{})}
	for _, line := range []string{
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"Subagent 2 is not done yet."}]}}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_1","name":"Bash","input":{"command":"ls"}}]}}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"Subagent 1 sent an interim report."}]}}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"Subagent 3 also sent one."}]}}`,
		`{"type":"result","subtype":"success","result":"Subagent 2 is not done yet.\n\nSubagent 1 sent an interim report.\n\nSubagent 3 also sent one.","is_error":false}`,
	} {
		conversation.appendStreamFromEvent(Event{Type: EventStdout, Data: line})
	}
	reply := conversation.streamMessage()
	for _, sentence := range []string{"Subagent 2 is not done yet.", "Subagent 1 sent an interim report.", "Subagent 3 also sent one."} {
		if n := strings.Count(reply, sentence); n != 1 {
			t.Fatalf("%q appears %d times in %q, want once", sentence, n, reply)
		}
	}
}

func TestEndsWithSummary(t *testing.T) {
	for _, test := range []struct {
		streamed, summary string
		want              bool
	}{
		{"A\nB", "B", true},
		{"A\nB\nC", "B\n\nC", true},
		{"A\n\nB", "A B", true},
		{"A\nB", "C", false},
		{"A\nB", "   ", false},
	} {
		if got := endsWithSummary(test.streamed, test.summary); got != test.want {
			t.Errorf("endsWithSummary(%q, %q) = %v, want %v", test.streamed, test.summary, got, test.want)
		}
	}
}
