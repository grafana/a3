package cesslog

import (
	"bytes"
	"strings"
	"testing"
)

const claudeStreamSample = `{"type":"system","subtype":"init","session_id":"abc","tools":["Bash","Read"]}
{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"Hello, I will run a command for you."}]},"session_id":"abc"}
{"type":"assistant","message":{"role":"assistant","content":[{"type":"thinking","thinking":"let me think about this carefully"}]},"session_id":"abc"}
{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"tool_1","name":"Bash","input":{"command":"ls -la","description":"list files"}}]},"session_id":"abc"}
{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"par"}}}
{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"tial"}}}
{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tool_1","content":"file1.txt\nfile2.txt","is_error":false}]},"session_id":"abc"}
{"type":"result","subtype":"success","result":"All done!","session_id":"abc"}
`

func TestSummaryWriterClaudeStream(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	w := newSummaryWriter(&buf)

	n, err := w.Write([]byte(claudeStreamSample))
	if err != nil {
		t.Fatal(err)
	}
	if n != len(claudeStreamSample) {
		t.Fatalf("n = %d, want %d", n, len(claudeStreamSample))
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	got := buf.String()

	mustContain := []string{
		"assistant: Hello, I will run a command for you.",
		"tool: Bash",
		"ls -la",
		"tool result: file1.txt",
	}
	for _, want := range mustContain {
		if !strings.Contains(got, want) {
			t.Errorf("summary missing %q\n--- summary ---\n%s", want, got)
		}
	}

	mustNotContain := []string{
		"system",
		"init",
		"stream_event",
		"content_block_delta",
		"partial",
		"thinking",
		"let me think",
		"All done!", // result dropped
		`"type"`,    // no raw JSON
	}
	for _, bad := range mustNotContain {
		if strings.Contains(got, bad) {
			t.Errorf("summary should not contain %q\n--- summary ---\n%s", bad, got)
		}
	}
}

func TestSummaryWriterSplitAcrossWrites(t *testing.T) {
	t.Parallel()

	line := `{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"split message"}]}}` + "\n"
	first := line[:40]
	second := line[40:]

	var buf bytes.Buffer
	w := newSummaryWriter(&buf)

	if _, err := w.Write([]byte(first)); err != nil {
		t.Fatal(err)
	}
	// Nothing should be emitted yet: the line is incomplete.
	if buf.Len() != 0 {
		t.Fatalf("premature output: %q", buf.String())
	}
	if _, err := w.Write([]byte(second)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	if got := buf.String(); !strings.Contains(got, "assistant: split message") {
		t.Fatalf("summary = %q", got)
	}
}

func TestSummaryWriterSkipsNonJSON(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	w := newSummaryWriter(&buf)

	input := "this is plain text\nnot json at all\n{malformed json\n"
	if _, err := w.Write([]byte(input)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	if got := buf.String(); got != "" {
		t.Fatalf("plain text produced summary: %q", got)
	}
}

func TestSummaryWriterTruncatesLongText(t *testing.T) {
	t.Parallel()

	longText := strings.Repeat("a", 1000)
	line := `{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"` + longText + `"}]}}` + "\n"

	var buf bytes.Buffer
	w := newSummaryWriter(&buf)
	if _, err := w.Write([]byte(line)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	got := buf.String()
	if !strings.Contains(got, ellipsis) {
		t.Fatalf("expected truncation marker, got %q", got)
	}
	// The full 1000-char run must not survive.
	if strings.Contains(got, longText) {
		t.Fatalf("text was not truncated: %q", got)
	}
}

func TestSummaryWriterCollapsesNewlines(t *testing.T) {
	t.Parallel()

	line := `{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"line one\nline two\n\nline three"}]}}` + "\n"

	var buf bytes.Buffer
	w := newSummaryWriter(&buf)
	if _, err := w.Write([]byte(line)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	got := strings.TrimRight(buf.String(), "\n")
	// Exactly one line emitted (no embedded newlines).
	if strings.Contains(got, "\n") {
		t.Fatalf("summary entry contains embedded newline: %q", got)
	}
	if !strings.Contains(got, "line one line two line three") {
		t.Fatalf("newlines not collapsed: %q", got)
	}
}

func TestSummaryWriterClosesFlushesFinalLine(t *testing.T) {
	t.Parallel()

	// No trailing newline; Close must still process the buffered line.
	line := `{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"final"}]}}`

	var buf bytes.Buffer
	w := newSummaryWriter(&buf)
	if _, err := w.Write([]byte(line)); err != nil {
		t.Fatal(err)
	}
	if buf.Len() != 0 {
		t.Fatalf("premature output before close: %q", buf.String())
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if got := buf.String(); !strings.Contains(got, "assistant: final") {
		t.Fatalf("Close did not flush final line: %q", got)
	}
}

func TestSummaryWriterToolResultError(t *testing.T) {
	t.Parallel()

	line := `{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"boom","is_error":true}]}}` + "\n"

	var buf bytes.Buffer
	w := newSummaryWriter(&buf)
	if _, err := w.Write([]byte(line)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	got := buf.String()
	if !strings.Contains(got, "tool result[error]:") {
		t.Fatalf("error flag missing: %q", got)
	}
	if !strings.Contains(got, "boom") {
		t.Fatalf("error content missing: %q", got)
	}
}
