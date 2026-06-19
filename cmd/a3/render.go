package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/grafana/a3/pkg/a3"
)

// Truncation limits and marker for rendered lines.
const (
	ellipsis    = "…"
	maxTextLen  = 2000
	maxInputLen = 120
)

// streamRenderer converts provider stdout events into a compact, human-readable
// conversation view. It understands Claude's stream-json output; lines it does
// not recognize as JSON are passed through unchanged so plain-text providers
// keep working.
//
// Durations are approximated from wall-clock time: each thinking/tool step is
// labeled with the elapsed time between when it started and the next event we
// observe. When a duration cannot be determined the prefix is omitted.
type streamRenderer struct {
	w   io.Writer
	raw bool

	// pending holds a step (thinking or tool use) awaiting its duration. We
	// know the start time but not yet the end; the next event closes it out.
	pending     *pendingStep
	lastErr     error
	thinkingSet bool
}

type pendingStep struct {
	label string    // already-formatted body, e.g. "thinking" or "Bash(ls -la)"
	start time.Time // when the step began
}

func newStreamRenderer(w io.Writer, raw bool) *streamRenderer {
	return &streamRenderer{w: w, raw: raw}
}

// Prompt emits the initial user prompt as the first "> " line.
func (r *streamRenderer) Prompt(prompt string) {
	if r.raw {
		return
	}
	text := collapse(prompt)
	if text == "" {
		return
	}
	r.write("> " + truncate(text, maxTextLen))
}

// Line renders a single provider stdout event.
func (r *streamRenderer) Line(ev a3.Event) {
	if r.raw {
		r.write(ev.Data)
		return
	}

	trimmed := strings.TrimSpace(ev.Data)
	if len(trimmed) == 0 {
		return
	}
	if trimmed[0] != '{' {
		// Non-JSON line from a plain-text provider: pass through unchanged.
		r.flushPending(ev.Time)
		r.write(ev.Data)
		return
	}

	var sl streamLine
	if err := json.Unmarshal([]byte(trimmed), &sl); err != nil {
		// Not stream-json we recognize: treat as plain text passthrough.
		r.flushPending(ev.Time)
		r.write(ev.Data)
		return
	}

	switch sl.Type {
	case "assistant":
		r.renderAssistant(sl, ev.Time)
	case "user":
		// tool_result and other incoming user blocks: dropped. The maintainer's
		// example does not show tool results, and they add noise.
		r.flushPending(ev.Time)
	default:
		// system/init, stream_event partials, result, etc. → drop, but use the
		// timestamp to close out any pending step's duration.
		r.flushPending(ev.Time)
	}
}

// Close flushes any buffered state.
func (r *streamRenderer) Close() error {
	r.flushPending(time.Time{})
	return r.lastErr
}

func (r *streamRenderer) renderAssistant(sl streamLine, now time.Time) {
	for _, block := range sl.Message.Content {
		switch block.Type {
		case "text":
			r.flushPending(now)
			text := truncate(collapse(block.Text), maxTextLen)
			if text == "" {
				continue
			}
			r.write("< " + text)
		case "thinking":
			// Start (or extend) a thinking step. The next event closes it out.
			r.startPending("thinking", now)
		case "tool_use":
			input := truncate(collapse(compactJSON(block.Input)), maxInputLen)
			r.startPending(block.Name+"("+input+")", now)
		default:
			// other block types → drop.
		}
	}
}

// startPending closes out any prior pending step (using now as its end) and
// records a new pending step beginning at now.
func (r *streamRenderer) startPending(label string, now time.Time) {
	r.flushPending(now)
	r.pending = &pendingStep{label: label, start: now}
}

// flushPending emits the pending step, computing its duration from start to
// now. If now is zero or before start, the duration prefix is omitted.
func (r *streamRenderer) flushPending(now time.Time) {
	if r.pending == nil {
		return
	}
	step := r.pending
	r.pending = nil

	prefix := ""
	if !step.start.IsZero() && !now.IsZero() && now.After(step.start) {
		secs := int(now.Sub(step.start).Round(time.Second) / time.Second)
		if secs < 1 {
			secs = 1
		}
		prefix = fmt.Sprintf("%ds ", secs)
	}
	r.write(prefix + step.label)
}

func (r *streamRenderer) write(line string) {
	if r.lastErr != nil {
		return
	}
	if _, err := io.WriteString(r.w, line+"\n"); err != nil {
		r.lastErr = err
	}
}

// streamLine is the top-level shape of a Claude stream-json line.
type streamLine struct {
	Type    string `json:"type"`
	Message struct {
		Role    string         `json:"role"`
		Content []contentBlock `json:"content"`
	} `json:"message"`
}

// contentBlock is one block inside an assistant or user message.
type contentBlock struct {
	Type  string          `json:"type"`
	Text  string          `json:"text"`
	Name  string          `json:"name"`
	Input json.RawMessage `json:"input"`
}

// compactJSON returns a compact one-line rendering of a JSON value.
func compactJSON(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var out bytes.Buffer
	if err := json.Compact(&out, raw); err != nil {
		return string(raw)
	}
	return out.String()
}

// collapse flattens internal whitespace (including newlines) to single spaces.
func collapse(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// truncate shortens s to at most max runes, appending an ellipsis marker.
func truncate(s string, max int) string {
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	return string(runes[:max]) + ellipsis
}
