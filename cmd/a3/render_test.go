package main

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/grafana/a3/pkg/a3"
)

// claudeStreamSample mirrors a realistic Claude stream-json transcript: a
// system/init line, an assistant text message, a thinking block, an assistant
// tool_use, partial stream_event deltas, a tool_result, and a final result.
const claudeStreamSample = `{"type":"system","subtype":"init","session_id":"abc","tools":["Bash","Read"]}
{"type":"assistant","message":{"role":"assistant","content":[{"type":"thinking","thinking":"let me think about this carefully"}]},"session_id":"abc"}
{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"OK let me search."}]},"session_id":"abc"}
{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"tool_1","name":"Bash","input":{"command":"ls -la","description":"list files"}}]},"session_id":"abc"}
{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"par"}}}
{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tool_1","content":"file1.txt\nfile2.txt","is_error":false}]},"session_id":"abc"}
{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"Here's the answer."}]},"session_id":"abc"}
{"type":"result","subtype":"success","result":"Here's the answer.","session_id":"abc"}
`

func TestRendererCompactView(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	r := newStreamRenderer(&buf, false)
	r.Prompt("user prompt to do something")

	base := time.Date(2026, 6, 18, 12, 0, 0, 0, time.UTC)
	for i, line := range strings.Split(strings.TrimRight(claudeStreamSample, "\n"), "\n") {
		r.Line(a3.Event{Type: a3.EventStdout, Time: base.Add(time.Duration(i) * time.Second), Data: line})
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}

	got := buf.String()
	mustContain := []string{
		"> user prompt to do something",
		"< OK let me search.",
		"< Here's the answer.",
		"thinking",
		"Bash(",
		"ls -la",
	}
	for _, want := range mustContain {
		if !strings.Contains(got, want) {
			t.Errorf("render missing %q\n--- render ---\n%s", want, got)
		}
	}

	mustNotContain := []string{
		"system",
		"init",
		"stream_event",
		"content_block_delta",
		`"type"`,
		"session_id",
	}
	for _, bad := range mustNotContain {
		if strings.Contains(got, bad) {
			t.Errorf("render should not contain %q\n--- render ---\n%s", bad, got)
		}
	}
}
