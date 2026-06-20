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
	Ignore Action = iota
	Passthrough
	Assistant
	Result
)

// BlockType is the Claude content block type.
type BlockType string

const (
	TextBlock     BlockType = "text"
	ThinkingBlock BlockType = "thinking"
	ToolUseBlock  BlockType = "tool_use"
)

// Line is the parsed form of one provider stdout line.
type Line struct {
	Action Action
	Blocks []Block
	Result ResultMetadata
}

// Block is one Claude assistant content block.
type Block struct {
	Type     BlockType
	ID       string
	Text     string
	Thinking string
	Name     string
	Input    string
}

// ResultMetadata is stable metadata from a Claude stream-json result line.
type ResultMetadata struct {
	Subtype       string
	SessionID     string
	Result        string
	IsError       *bool
	DurationMS    *int64
	DurationAPIMS *int64
	NumTurns      *int64
	TotalCostUSD  *float64
	Model         string
	Usage         map[string]int64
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
	case "result":
		return Line{Action: Result, Result: sl.resultMetadata()}
	default:
		return Line{Action: Ignore}
	}

	blocks := make([]Block, 0, len(sl.Message.Content))
	for _, block := range sl.Message.Content {
		blocks = append(blocks, Block{
			Type:     BlockType(block.Type),
			ID:       block.ID,
			Text:     block.Text,
			Thinking: block.Thinking,
			Name:     block.Name,
			Input:    compactJSON(block.Input),
		})
	}
	return Line{Action: Assistant, Blocks: blocks}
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
	Type     string          `json:"type"`
	ID       string          `json:"id"`
	Text     string          `json:"text"`
	Thinking string          `json:"thinking"`
	Name     string          `json:"name"`
	Input    json.RawMessage `json:"input"`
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
