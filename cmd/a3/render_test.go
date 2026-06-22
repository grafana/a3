// Test overview:
//
// System under test: the CLI renderer that converts provider output streams into terminal output modes.
// These tests exercise compact rendering, raw JSON passthrough, plain-text fallback, duration formatting, and color decisions.
// The suite protects readable default output while preserving raw provider data when requested.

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
	r := newStreamRenderer(&buf, false, false)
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
		// The full conversation includes what each tool returned and a
		// closing run summary, not just the assistant's turns.
		"file1.txt file2.txt",
		toolResultMarker,
		resultSeparator,
		"success",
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
	r := newStreamRenderer(&buf, true, false)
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
	r := newStreamRenderer(&buf, false, false)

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

// The duration prefix was removed: in the GitHub Action log the next event
// always arrived within a second, so every step was labelled "1s". Steps now
// render without any leading time, regardless of the wall-clock gap.
func TestRendererOmitsDurationPrefix(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	r := newStreamRenderer(&buf, false, false)

	base := time.Date(2026, 6, 18, 12, 0, 0, 0, time.UTC)
	r.Line(a3.Event{Type: a3.EventStdout, Time: base, Data: `{"type":"assistant","message":{"role":"assistant","content":[{"type":"thinking","thinking":"hmm"}]}}`})
	r.Line(a3.Event{Type: a3.EventStdout, Time: base.Add(5 * time.Second), Data: `{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"ls"}}]}}`})
	r.Line(a3.Event{Type: a3.EventStdout, Time: base.Add(7 * time.Second), Data: `{"type":"result","subtype":"success"}`})
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}

	got := buf.String()
	want := "thinking\nBash({\"command\":\"ls\"})\n" + resultSeparator + "\nsuccess\n"
	if got != want {
		t.Fatalf("render = %q, want %q", got, want)
	}
}

// Tool results are part of the full conversation: they render under the call
// that produced them, muted as supporting detail, while a failing result is
// coloured so it stands out. The closing result line summarises the run.
func TestRendererShowsToolResultsAndSummary(t *testing.T) {
	t.Parallel()

	t.Run("success is muted", func(t *testing.T) {
		t.Parallel()

		var buf bytes.Buffer
		r := newStreamRenderer(&buf, false, true)
		r.Line(a3.Event{Type: a3.EventStdout, Data: `{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"file1.txt\nfile2.txt","is_error":false}]}}`})
		r.Line(a3.Event{Type: a3.EventStdout, Data: `{"type":"result","subtype":"success","duration_ms":1234,"num_turns":3,"total_cost_usd":0.0123}`})
		if err := r.Close(); err != nil {
			t.Fatal(err)
		}

		got := buf.String()
		cases := []string{
			ansiDim + toolResultMarker + "file1.txt file2.txt" + ansiReset,
			ansiDim + resultSeparator + ansiReset,
			"success",
			"3 turns",
			"1.2s",
			"$0.0123",
		}
		for _, want := range cases {
			if !strings.Contains(got, want) {
				t.Errorf("render missing %q\n--- render ---\n%q", want, got)
			}
		}
	})

	t.Run("error stands out", func(t *testing.T) {
		t.Parallel()

		var buf bytes.Buffer
		r := newStreamRenderer(&buf, false, true)
		r.Line(a3.Event{Type: a3.EventStdout, Data: `{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":[{"type":"text","text":"boom"}],"is_error":true}]}}`})
		if err := r.Close(); err != nil {
			t.Fatal(err)
		}

		if got := buf.String(); !strings.Contains(got, ansiRed+toolResultMarker+"boom"+ansiReset) {
			t.Errorf("error tool result should be coloured red:\n%q", got)
		}
	})
}

// Without colour enabled the renderer never emits ANSI escape sequences, so the
// compact view stays plain text for terminals and logs that do not render them.
func TestRendererNoColorByDefault(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	r := newStreamRenderer(&buf, false, false)
	r.Prompt("do a thing")
	for _, line := range strings.Split(strings.TrimRight(claudeStreamSample, "\n"), "\n") {
		r.Line(a3.Event{Type: a3.EventStdout, Data: line})
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}

	if strings.Contains(buf.String(), "\x1b[") {
		t.Fatalf("expected no ANSI escapes when colour is disabled:\n%q", buf.String())
	}
}

// Dialogue is the conversation a reader follows, so it is set apart with blank
// lines above and below while the mechanical tool-call lines stay clustered.
func TestRendererSpacesDialogue(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	r := newStreamRenderer(&buf, false, false)
	r.Prompt("question")
	r.Line(a3.Event{Type: a3.EventStdout, Data: `{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"first reply"}]}}`})
	r.Line(a3.Event{Type: a3.EventStdout, Data: `{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"ls"}}]}}`})
	r.Line(a3.Event{Type: a3.EventStdout, Data: `{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"second reply"}]}}`})
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}

	want := "> question\n\n< first reply\n\nBash({\"command\":\"ls\"})\n\n< second reply\n\n"
	if got := buf.String(); got != want {
		t.Fatalf("render = %q, want %q", got, want)
	}
}

// With colour enabled the renderer mutes background detail (the prompt marker,
// thinking, and the whole tool call including its name and the quotes around
// string values) and highlights only what a reader scans for (the assistant
// reply marker and the field values in a tool call).
func TestRendererColorMutesAndHighlights(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	r := newStreamRenderer(&buf, false, true)
	r.Prompt("do a thing")
	r.Line(a3.Event{Type: a3.EventStdout, Data: `{"type":"assistant","message":{"role":"assistant","content":[{"type":"thinking","thinking":"hmm"}]}}`})
	r.Line(a3.Event{Type: a3.EventStdout, Data: `{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"the answer"}]}}`})
	r.Line(a3.Event{Type: a3.EventStdout, Data: `{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"ls","limit":2,"recursive":true,"missing":null}}]}}`})
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}

	got := buf.String()
	cases := []struct {
		desc string
		want string
	}{
		{"prompt marker muted", ansiDim + "> " + ansiReset},
		{"thinking muted", ansiDim + "thinking" + ansiReset},
		{"assistant marker highlighted", ansiCyan + "< " + ansiReset},
		{"tool name muted", ansiDim + "Bash" + ansiReset},
		{"opening paren muted", ansiDim + "(" + ansiReset},
		{"object braces muted", ansiDim + "{" + ansiReset},
		{"key muted", ansiDim + `"command"` + ansiReset},
		{"colon muted", ansiDim + ":" + ansiReset},
		{"string value quotes muted", ansiDim + `"` + ansiReset + ansiGreen + "ls" + ansiReset + ansiDim + `"` + ansiReset},
		{"string value highlighted", ansiGreen + "ls" + ansiReset},
		{"number value highlighted", ansiYellow + "2" + ansiReset},
		{"bool value highlighted", ansiMagenta + "true" + ansiReset},
		{"null value muted", ansiDim + "null" + ansiReset},
		{"closing paren muted", ansiDim + ")" + ansiReset},
	}
	for _, tc := range cases {
		if !strings.Contains(got, tc.want) {
			t.Errorf("%s: render missing %q\n--- render ---\n%q", tc.desc, tc.want, got)
		}
	}

	if strings.Contains(got, ansiDim+`({"command":"ls"`+ansiReset) {
		t.Fatalf("tool arguments should be token-styled, not dimmed as one blob:\n%q", got)
	}
}
