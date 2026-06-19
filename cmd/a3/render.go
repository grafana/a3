package main

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"

	"github.com/grafana/a3/pkg/a3"
)

// Truncation limits and marker for rendered lines.
const (
	ellipsis    = "…"
	maxTextLen  = 2000
	maxInputLen = 120
)

// ANSI colour codes used to keep the conversation view minimalist but readable:
// muted detail recedes, highlighted markers and tool names stand out. They are
// emitted only when colour is enabled; otherwise the paint helper returns the
// text unchanged.
const (
	ansiReset = "\x1b[0m"
	ansiDim   = "\x1b[2m"
	ansiCyan  = "\x1b[36m"
)

// streamRenderer converts provider stdout events into a compact, human-readable
// conversation view. It understands Claude's stream-json output; lines it does
// not recognize as JSON are passed through unchanged so plain-text providers
// keep working.
type streamRenderer struct {
	w     io.Writer
	raw   bool
	color bool

	lastErr error
}

func newStreamRenderer(w io.Writer, raw, color bool) *streamRenderer {
	return &streamRenderer{w: w, raw: raw, color: color}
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
	r.write(r.paint(ansiDim, "> ") + truncate(text, maxTextLen))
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
		r.write(ev.Data)
		return
	}

	var sl streamLine
	if err := json.Unmarshal([]byte(trimmed), &sl); err != nil {
		// Not stream-json we recognize: treat as plain text passthrough.
		r.write(ev.Data)
		return
	}

	// Only assistant messages render; system/init, stream_event partials,
	// tool_result user blocks, and result lines are dropped as noise.
	if sl.Type == "assistant" {
		r.renderAssistant(sl)
	}
}

// Close flushes any buffered state.
func (r *streamRenderer) Close() error {
	return r.lastErr
}

func (r *streamRenderer) renderAssistant(sl streamLine) {
	for _, block := range sl.Message.Content {
		switch block.Type {
		case "text":
			text := truncate(collapse(block.Text), maxTextLen)
			if text == "" {
				continue
			}
			r.write(r.paint(ansiCyan, "< ") + text)
		case "thinking":
			r.write(r.paint(ansiDim, "thinking"))
		case "tool_use":
			input := truncate(collapse(compactJSON(block.Input)), maxInputLen)
			r.write(r.paint(ansiCyan, block.Name) + r.paint(ansiDim, "("+input+")"))
		default:
			// other block types → drop.
		}
	}
}

// paint wraps s in an ANSI colour code (reset afterwards) when colour is
// enabled. With colour off, or for empty text, it returns s unchanged.
func (r *streamRenderer) paint(code, s string) string {
	if !r.color || s == "" {
		return s
	}
	return code + s + ansiReset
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
