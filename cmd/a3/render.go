package main

import (
	"fmt"
	"io"
	"strings"

	"github.com/grafana/a3/cmd/a3/internal/a3claude"
	"github.com/grafana/a3/pkg/a3"
)

// Truncation limits and markers for rendered lines.
const (
	ellipsis     = "…"
	maxTextLen   = 2000
	maxInputLen  = 120
	maxResultLen = 120

	// Special characters break the conversation up without resorting to emoji:
	// a corner ties a tool result to the call above it, a rule closes the run.
	toolResultMarker = "  ⎿ "
	resultSeparator  = "─────────────────────────────"
	summarySeparator = " · "
)

// ANSI colour codes used to keep the conversation view minimalist but readable:
// muted detail recedes while the dialogue marker and a tool call's field values
// stand out. A tool call is muted in full — its name, the JSON punctuation, and
// the quotes around string values all recede so only the values stay bright.
// Codes are emitted only when colour is enabled; otherwise the paint helper
// returns text unchanged.
const (
	ansiReset   = "\x1b[0m"
	ansiDim     = "\x1b[2m"
	ansiCyan    = "\x1b[36m"
	ansiGreen   = "\x1b[32m"
	ansiYellow  = "\x1b[33m"
	ansiMagenta = "\x1b[35m"
	ansiRed     = "\x1b[31m"
)

// streamRenderer converts provider stdout events into a compact, human-readable
// conversation view. It understands Claude's stream-json output; lines it does
// not recognize as JSON are passed through unchanged so plain-text providers
// keep working.
type streamRenderer struct {
	w     io.Writer
	raw   bool
	color bool

	started   bool
	lastBlank bool
	lastErr   error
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

	line := a3claude.ParseLine(ev.Data)
	switch line.Action {
	case a3claude.Passthrough:
		r.write(ev.Data)
	case a3claude.Assistant:
		r.renderAssistant(line.Blocks)
	case a3claude.User:
		r.renderToolResults(line.Blocks)
	case a3claude.Result:
		r.renderResult(line.Result)
	}
}

// Close flushes any buffered state.
func (r *streamRenderer) Close() error {
	return r.lastErr
}

func (r *streamRenderer) renderAssistant(blocks []a3claude.Block) {
	for _, block := range blocks {
		switch block.Type {
		case a3claude.TextBlock:
			text := truncate(collapse(block.Text), maxTextLen)
			if text == "" {
				continue
			}
			// Dialogue is the conversation, so give it room to breathe.
			r.blank()
			r.write(r.paint(ansiCyan, "< ") + text)
			r.blank()
		case a3claude.ThinkingBlock:
			r.write(r.paint(ansiDim, "thinking"))
		case a3claude.ToolUseBlock:
			input := truncate(collapse(block.Input), maxInputLen)
			// The whole tool call is muted; only its field values stay bright.
			r.write(r.paint(ansiDim, block.Name) + r.renderToolInput(input))
		default:
			// other block types → drop.
		}
	}
}

// renderToolResults shows what each tool call returned, nested under the call
// with a corner marker. Output is supporting detail, so it is muted; a failing
// result is coloured instead so it does not disappear into the background.
func (r *streamRenderer) renderToolResults(blocks []a3claude.Block) {
	for _, block := range blocks {
		if block.Type != a3claude.ToolResultBlock {
			continue
		}
		text := truncate(collapse(block.Text), maxResultLen)
		if text == "" {
			text = "(no output)"
		}
		style := ansiDim
		if block.IsError {
			style = ansiRed
		}
		r.write(r.paint(style, toolResultMarker+text))
	}
}

// renderResult closes the run with a rule and a muted one-line summary. The
// final result text is omitted because it repeats the last assistant message.
func (r *streamRenderer) renderResult(meta a3claude.ResultMetadata) {
	r.write(r.paint(ansiDim, resultSeparator))
	summary := resultSummary(meta)
	if summary == "" {
		return
	}
	style := ansiDim
	if meta.IsError != nil && *meta.IsError {
		style = ansiRed
	}
	r.write(r.paint(style, summary))
}

func (r *streamRenderer) renderToolInput(input string) string {
	if !r.color {
		return "(" + input + ")"
	}
	return r.paint(ansiDim, "(") + r.highlightJSON(input) + r.paint(ansiDim, ")")
}

func (r *streamRenderer) highlightJSON(s string) string {
	if !r.color || s == "" {
		return s
	}

	var b strings.Builder
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case c == '"':
			end := scanJSONString(s, i)
			// Only field values are interesting enough to highlight; keys recede
			// with the rest of the muted tool call. A value's surrounding quotes
			// are formatting, so they stay muted while the value itself is bright.
			if isJSONStringKey(s, end) {
				b.WriteString(r.paint(ansiDim, s[i:end]))
			} else {
				b.WriteString(r.paintStringValue(s[i:end]))
			}
			i = end
		case strings.ContainsRune("{}[]:,", rune(c)):
			b.WriteString(r.paint(ansiDim, s[i:i+1]))
			i++
		case hasJSONLiteralAt(s, i, "true") || hasJSONLiteralAt(s, i, "false"):
			end := scanJSONLiteral(s, i)
			b.WriteString(r.paint(ansiMagenta, s[i:end]))
			i = end
		case hasJSONLiteralAt(s, i, "null"):
			end := i + len("null")
			b.WriteString(r.paint(ansiDim, s[i:end]))
			i = end
		case c == '-' || (c >= '0' && c <= '9'):
			end := scanJSONNumber(s, i)
			b.WriteString(r.paint(ansiYellow, s[i:end]))
			i = end
		default:
			b.WriteByte(c)
			i++
		}
	}
	return b.String()
}

// paintStringValue highlights a JSON string value while muting the quotes that
// surround it, so the quotes read as formatting rather than content. A token
// that is not a well-formed quoted string is highlighted whole as a fallback.
func (r *streamRenderer) paintStringValue(token string) string {
	if len(token) < 2 || token[0] != '"' || token[len(token)-1] != '"' {
		return r.paint(ansiGreen, token)
	}
	inner := token[1 : len(token)-1]
	return r.paint(ansiDim, `"`) + r.paint(ansiGreen, inner) + r.paint(ansiDim, `"`)
}

// paint wraps s in an ANSI colour code (reset afterwards) when colour is
// enabled. With colour off, or for empty text, it returns s unchanged.
func (r *streamRenderer) paint(code, s string) string {
	if !r.color || s == "" {
		return s
	}
	return code + s + ansiReset
}

// blank emits a single blank line as a separator, collapsing repeats and never
// leading the output so dialogue spacing stays tidy.
func (r *streamRenderer) blank() {
	if !r.started || r.lastBlank {
		return
	}
	r.write("")
}

func (r *streamRenderer) write(line string) {
	if r.lastErr != nil {
		return
	}
	if _, err := io.WriteString(r.w, line+"\n"); err != nil {
		r.lastErr = err
		return
	}
	r.started = true
	r.lastBlank = line == ""
}

func scanJSONString(s string, start int) int {
	i := start + 1
	for i < len(s) {
		switch s[i] {
		case '\\':
			i += 2
		case '"':
			return i + 1
		default:
			i++
		}
	}
	return len(s)
}

func isJSONStringKey(s string, tokenEnd int) bool {
	i := skipJSONSpace(s, tokenEnd)
	return i < len(s) && s[i] == ':'
}

func skipJSONSpace(s string, start int) int {
	for start < len(s) {
		switch s[start] {
		case ' ', '\t', '\r', '\n':
			start++
		default:
			return start
		}
	}
	return start
}

func hasJSONLiteralAt(s string, start int, lit string) bool {
	end := start + len(lit)
	if end > len(s) || s[start:end] != lit {
		return false
	}
	if end == len(s) {
		return true
	}
	return strings.ContainsRune("{}[]:, \t\r\n", rune(s[end]))
}

func scanJSONLiteral(s string, start int) int {
	for start < len(s) && s[start] >= 'a' && s[start] <= 'z' {
		start++
	}
	return start
}

func scanJSONNumber(s string, start int) int {
	i := start
	if i < len(s) && s[i] == '-' {
		i++
	}
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	if i < len(s) && s[i] == '.' {
		i++
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
		}
	}
	if i < len(s) && (s[i] == 'e' || s[i] == 'E') {
		i++
		if i < len(s) && (s[i] == '+' || s[i] == '-') {
			i++
		}
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
		}
	}
	if i == start {
		return start + 1
	}
	return i
}

// resultSummary builds a compact run summary such as
// "success · 3 turns · 1.2s · $0.0123", omitting any field the provider did
// not report.
func resultSummary(meta a3claude.ResultMetadata) string {
	var parts []string
	if status := resultStatus(meta); status != "" {
		parts = append(parts, status)
	}
	if meta.NumTurns != nil {
		parts = append(parts, fmt.Sprintf("%d turns", *meta.NumTurns))
	}
	if meta.DurationMS != nil {
		parts = append(parts, formatDuration(*meta.DurationMS))
	}
	if meta.TotalCostUSD != nil && *meta.TotalCostUSD > 0 {
		parts = append(parts, fmt.Sprintf("$%.4f", *meta.TotalCostUSD))
	}
	return strings.Join(parts, summarySeparator)
}

func resultStatus(meta a3claude.ResultMetadata) string {
	if meta.IsError != nil && *meta.IsError {
		return "error"
	}
	return meta.Subtype
}

// formatDuration renders milliseconds as a short human duration: "820ms",
// "1.2s", or "1m05s".
func formatDuration(ms int64) string {
	if ms < 1000 {
		return fmt.Sprintf("%dms", ms)
	}
	seconds := float64(ms) / 1000
	if seconds < 60 {
		return fmt.Sprintf("%.1fs", seconds)
	}
	whole := ms / 1000
	return fmt.Sprintf("%dm%02ds", whole/60, whole%60)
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
