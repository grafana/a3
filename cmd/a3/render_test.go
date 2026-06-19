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

func TestRendererRawPassesJSONThrough(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	r := newStreamRenderer(&buf, true)
	r.Prompt("ignored in raw mode")

	lines := strings.Split(strings.TrimRight(claudeStreamSample, "\n"), "\n")
	for _, line := range lines {
		r.Line(a3.Event{Type: a3.EventStdout, Data: line})
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}

	got := buf.String()
	// Raw mode emits the JSON lines verbatim and never the compact markers.
	for _, line := range lines {
		if !strings.Contains(got, line) {
			t.Errorf("raw output missing line %q\n--- raw ---\n%s", line, got)
		}
	}
	if strings.Contains(got, "> ignored") {
		t.Errorf("raw mode should not emit the prompt line:\n%s", got)
	}
	if strings.Contains(got, "< OK let me search.") {
		t.Errorf("raw mode should not render compact assistant lines:\n%s", got)
	}
}

func TestRendererPlainTextPassthrough(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	r := newStreamRenderer(&buf, false)

	for _, line := range []string{"hello from a plain provider", "second line", "{not valid json"} {
		r.Line(a3.Event{Type: a3.EventStdout, Data: line})
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}

	want := "hello from a plain provider\nsecond line\n{not valid json\n"
	if got := buf.String(); got != want {
		t.Fatalf("passthrough = %q, want %q", got, want)
	}
}

func TestRendererDurationPrefix(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	r := newStreamRenderer(&buf, false)

	base := time.Date(2026, 6, 18, 12, 0, 0, 0, time.UTC)
	// Thinking starts at t=0; the tool_use arrives at t=5s, closing thinking.
	r.Line(a3.Event{Type: a3.EventStdout, Time: base, Data: `{"type":"assistant","message":{"role":"assistant","content":[{"type":"thinking","thinking":"hmm"}]}}`})
	// Tool use begins at t=5s; the next event (result) arrives at t=7s.
	r.Line(a3.Event{Type: a3.EventStdout, Time: base.Add(5 * time.Second), Data: `{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"ls"}}]}}`})
	r.Line(a3.Event{Type: a3.EventStdout, Time: base.Add(7 * time.Second), Data: `{"type":"result","subtype":"success"}`})
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}

	got := buf.String()
	if !strings.Contains(got, "5s thinking") {
		t.Errorf("expected '5s thinking' duration prefix\n--- render ---\n%s", got)
	}
	if !strings.Contains(got, "2s Bash(") {
		t.Errorf("expected '2s Bash(' duration prefix\n--- render ---\n%s", got)
	}
}

func TestRendererOmitsDurationWhenUnknown(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	r := newStreamRenderer(&buf, false)

	// No timestamps: a tool use with no following event to measure against.
	r.Line(a3.Event{Type: a3.EventStdout, Data: `{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"Read","input":{"file":"x"}}]}}`})
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}

	got := strings.TrimRight(buf.String(), "\n")
	if got != "Read({\"file\":\"x\"})" {
		t.Fatalf("expected no duration prefix, got %q", got)
	}
}
