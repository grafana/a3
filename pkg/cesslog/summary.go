package cesslog

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

// Truncation limits and marker for summary entries.
const (
	ellipsis      = "…"
	maxTextLen    = 500
	maxInputLen   = 200
	maxResultLen  = 200
	maxBufferLine = 1 << 20 // guard against unbounded buffering of a single line
)

// summaryWriter is a tee writer that consumes provider stdout and emits a
// concise, human-scannable summary of high-level activity: incoming/outgoing
// chat messages and tool use. It understands Claude's stream-json output and
// silently skips anything it does not recognize, so plain-text providers
// produce an empty summary.
//
// It never breaks the main copy: Write returns len(p) for normal operation and
// only surfaces an error if the underlying writer fails.
type summaryWriter struct {
	w   io.Writer
	buf bytes.Buffer
}

func newSummaryWriter(w io.Writer) *summaryWriter {
	return &summaryWriter{w: w}
}

// Write buffers input and processes complete newline-delimited lines, retaining
// any trailing partial line for the next call.
func (s *summaryWriter) Write(p []byte) (int, error) {
	s.buf.Write(p)

	for {
		data := s.buf.Bytes()
		idx := bytes.IndexByte(data, '\n')
		if idx < 0 {
			// No complete line yet. Avoid unbounded growth from a single huge line.
			if s.buf.Len() > maxBufferLine {
				s.buf.Reset()
			}
			break
		}

		line := make([]byte, idx)
		copy(line, data[:idx])
		// Drop the consumed line (including the newline) from the buffer.
		s.buf.Next(idx + 1)

		if err := s.processLine(line); err != nil {
			return len(p), err
		}
	}
	return len(p), nil
}

// Close processes any final unterminated line.
func (s *summaryWriter) Close() error {
	if s.buf.Len() == 0 {
		return nil
	}
	line := s.buf.Bytes()
	err := s.processLine(line)
	s.buf.Reset()
	return err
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
	Type    string          `json:"type"`
	Text    string          `json:"text"`
	Name    string          `json:"name"`
	Input   json.RawMessage `json:"input"`
	Content json.RawMessage `json:"content"`
	IsError bool            `json:"is_error"`
}

// processLine parses a single line as Claude stream-json and emits any summary
// entries. Malformed or unrecognized lines are skipped silently.
func (s *summaryWriter) processLine(line []byte) error {
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil
	}

	var sl streamLine
	if err := json.Unmarshal(trimmed, &sl); err != nil {
		return nil // skip malformed lines
	}

	switch sl.Type {
	case "assistant":
		return s.emitAssistant(sl)
	case "user":
		return s.emitUser(sl)
	default:
		// system/init, stream_event, result, thinking-only, etc. → drop.
		return nil
	}
}

func (s *summaryWriter) emitAssistant(sl streamLine) error {
	for _, block := range sl.Message.Content {
		switch block.Type {
		case "text":
			text := truncate(collapse(block.Text), maxTextLen)
			if text == "" {
				continue
			}
			if err := s.emit("assistant: " + text); err != nil {
				return err
			}
		case "tool_use":
			input := truncate(collapse(compactJSON(block.Input)), maxInputLen)
			if err := s.emit(strings.TrimSpace("tool: " + block.Name + " " + input)); err != nil {
				return err
			}
		default:
			// thinking and other block types → drop.
		}
	}
	return nil
}

func (s *summaryWriter) emitUser(sl streamLine) error {
	for _, block := range sl.Message.Content {
		if block.Type != "tool_result" {
			continue
		}
		label := "tool result"
		if block.IsError {
			label = "tool result[error]"
		}
		content := truncate(collapse(toolResultText(block.Content)), maxResultLen)
		if err := s.emit(strings.TrimSpace(label + ": " + content)); err != nil {
			return err
		}
	}
	return nil
}

func (s *summaryWriter) emit(line string) error {
	_, err := io.WriteString(s.w, line+"\n")
	return err
}

// toolResultText renders a tool_result content field, which may be a plain
// string or an array of content blocks.
func toolResultText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var str string
	if err := json.Unmarshal(raw, &str); err == nil {
		return str
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &blocks); err == nil {
		parts := make([]string, 0, len(blocks))
		for _, b := range blocks {
			if b.Text != "" {
				parts = append(parts, b.Text)
			}
		}
		return strings.Join(parts, " ")
	}
	return string(raw)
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

var _ io.WriteCloser = (*summaryWriter)(nil)

// summaryPath derives the summary log path from a raw log path by replacing the
// trailing ".log" with ".summary.log".
func summaryPath(rawPath string) string {
	return fmt.Sprintf("%s.summary.log", strings.TrimSuffix(rawPath, ".log"))
}
