// Package a3claude parses Claude stream-json output into small rendering events.
package a3claude

import (
	"bytes"
	"encoding/json"
	"strings"
)

// Action describes how a Claude stream-json line should be handled by a caller.
type Action int

const (
	// Ignore means the line should not be rendered.
	Ignore Action = iota
	// Passthrough means the line was not recognized as Claude JSON.
	Passthrough
	// Assistant means the line contains assistant content blocks.
	Assistant
	// User means the line contains user-side content such as tool results.
	User
	// Result means the line contains final Claude result metadata.
	Result
)

// BlockType is the Claude content block type.
type BlockType string

const (
	// TextBlock is ordinary natural-language text.
	TextBlock BlockType = "text"
	// ThinkingBlock is Claude thinking text when the provider emits it.
	ThinkingBlock BlockType = "thinking"
	// ToolUseBlock is a Claude tool-call request.
	ToolUseBlock BlockType = "tool_use"
	// ToolResultBlock is the user-side result of a tool call.
	ToolResultBlock BlockType = "tool_result"
)

// Line is the parsed form of one provider stdout line.
type Line struct {
	// Action tells callers how to handle this line.
	Action Action
	// Blocks contains parsed assistant or user content blocks.
	Blocks []Block
	// Result contains final-run metadata when Action is Result.
	Result ResultMetadata
}

// Block is one Claude content block from an assistant or user message.
type Block struct {
	// Type is the Claude content block type.
	Type BlockType
	// ID is the provider block or tool-call identifier when present.
	ID string
	// Text is text content for text and tool-result blocks.
	Text string
	// Thinking is thinking content for thinking blocks.
	Thinking string
	// Name is the tool name for tool-use blocks.
	Name string
	// Input is compact JSON input for tool-use blocks.
	Input string
	// ToolUseID links a tool result back to its tool-use block.
	ToolUseID string
	// IsError reports whether a tool result is an error.
	IsError bool
}

// ResultMetadata is stable metadata from a Claude stream-json result line.
type ResultMetadata struct {
	// Subtype is Claude's result subtype.
	Subtype string
	// SessionID is Claude's continuation session ID.
	SessionID string
	// Result is the final assistant text when Claude includes it.
	Result string
	// IsError preserves Claude's nullable is_error field.
	IsError *bool
	// DurationMS is Claude's total wall-clock duration in milliseconds.
	DurationMS *int64
	// DurationAPIMS is Claude's API time in milliseconds.
	DurationAPIMS *int64
	// NumTurns is Claude's reported turn count.
	NumTurns *int64
	// TotalCostUSD is Claude's reported total cost in US dollars.
	TotalCostUSD *float64
	// Model is the model Claude reported for the run.
	Model string
	// Usage contains Claude token usage counters by provider field name.
	Usage map[string]int64
}

// ParseLine parses one Claude stream-json line.
func ParseLine(data string) Line {
	trimmed := strings.TrimSpace(data)
	if trimmed == "" {
		return Line{Action: Ignore}
	}
	if trimmed[0] != '{' {
		return Line{Action: Passthrough}
	}

	var sl streamLine
	if err := json.Unmarshal([]byte(trimmed), &sl); err != nil {
		return Line{Action: Passthrough}
	}
	switch sl.Type {
	case "assistant":
		return Line{Action: Assistant, Blocks: assistantBlocks(sl.Message.Content)}
	case "user":
		return Line{Action: User, Blocks: toolResultBlocks(sl.Message.Content)}
	case "result":
		return Line{Action: Result, Result: sl.resultMetadata()}
	default:
		return Line{Action: Ignore}
	}
}

// assistantBlocks converts the content of an assistant message into renderable
// blocks, compacting any tool-call input to a single line.
func assistantBlocks(content []contentBlock) []Block {
	blocks := make([]Block, 0, len(content))
	for _, block := range content {
		blocks = append(blocks, Block{
			Type:     BlockType(block.Type),
			ID:       block.ID,
			Text:     block.Text,
			Thinking: block.Thinking,
			Name:     block.Name,
			Input:    compactJSON(block.Input),
		})
	}
	return blocks
}

// toolResultBlocks extracts the tool_result blocks from a user message so the
// renderer can show what each tool call returned. Non tool_result content is
// dropped because it only repeats prompt text already shown elsewhere.
func toolResultBlocks(content []contentBlock) []Block {
	blocks := make([]Block, 0, len(content))
	for _, block := range content {
		if block.Type != string(ToolResultBlock) {
			continue
		}
		result := Block{
			Type:      ToolResultBlock,
			ToolUseID: block.ToolUseID,
			Text:      toolResultText(block.Content),
		}
		if block.IsError != nil {
			result.IsError = *block.IsError
		}
		blocks = append(blocks, result)
	}
	return blocks
}

// streamLine is the top-level shape of a Claude stream-json line.
type streamLine struct {
	Type          string          `json:"type"`
	Subtype       string          `json:"subtype"`
	SessionID     string          `json:"session_id"`
	Result        string          `json:"result"`
	IsError       *bool           `json:"is_error"`
	DurationMS    *int64          `json:"duration_ms"`
	DurationAPIMS *int64          `json:"duration_api_ms"`
	NumTurns      *int64          `json:"num_turns"`
	TotalCostUSD  *float64        `json:"total_cost_usd"`
	Model         string          `json:"model"`
	Usage         json.RawMessage `json:"usage"`
	Message       struct {
		Role    string         `json:"role"`
		Content []contentBlock `json:"content"`
	} `json:"message"`
}

func (l streamLine) resultMetadata() ResultMetadata {
	return ResultMetadata{
		Subtype:       l.Subtype,
		SessionID:     l.SessionID,
		Result:        l.Result,
		IsError:       l.IsError,
		DurationMS:    l.DurationMS,
		DurationAPIMS: l.DurationAPIMS,
		NumTurns:      l.NumTurns,
		TotalCostUSD:  l.TotalCostUSD,
		Model:         l.Model,
		Usage:         usageMetadata(l.Usage),
	}
}

// contentBlock is one block inside an assistant or user message.
type contentBlock struct {
	Type      string          `json:"type"`
	ID        string          `json:"id"`
	Text      string          `json:"text"`
	Thinking  string          `json:"thinking"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
	IsError   *bool           `json:"is_error"`
}

// toolResultText flattens a tool_result's content into plain text. Claude sends
// it either as a JSON string or as an array of text blocks, so both are
// handled; anything else falls back to the raw JSON.
func toolResultText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var text string
	if err := json.Unmarshal(raw, &text); err == nil {
		return text
	}
	var parts []contentBlock
	if err := json.Unmarshal(raw, &parts); err == nil {
		var b strings.Builder
		for _, part := range parts {
			if part.Type == string(TextBlock) {
				b.WriteString(part.Text)
			}
		}
		return b.String()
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

func usageMetadata(raw json.RawMessage) map[string]int64 {
	if len(raw) == 0 {
		return nil
	}
	var usage map[string]int64
	if err := json.Unmarshal(raw, &usage); err != nil {
		return nil
	}
	return cloneUsage(usage)
}

func cloneUsage(in map[string]int64) map[string]int64 {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]int64, len(in))
	for key, value := range in {
		out[key] = value
	}
	return out
}
