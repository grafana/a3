// Package qwen implements Qwen CLI command construction and stream parsing.
//
// Managed Qwen conversations run the CLI as an Agent Client Protocol agent and
// are driven by the shared acp runtime. Parse remains for exact commands built
// by callers against Qwen's own stream-json output.
package qwen

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"unicode/utf8"

	"github.com/grafana/a3/internal/providers"
)

const maxActivityDetailBytes = 2048

// Build returns the Qwen CLI command for req.
//
// The prompt, resumed session, and model travel over the Agent Client Protocol
// rather than argv, so only the transport flag and caller arguments appear here.
func Build(req providers.Request) (providers.CommandSpec, error) {
	if err := rejectManagedArgs(req.ExtraArgs,
		"--acp", "--experimental-acp", "--output-format", "-o", "--include-partial-messages", "--prompt", "-p", "--prompt-interactive", "-i", "--resume", "-r", "--continue", "-c",
	); err != nil {
		return providers.CommandSpec{}, err
	}
	args := []string{"--acp"}
	args = append(args, req.ExtraArgs...)
	return providers.CommandSpec{
		Path:    commandPath(req, "A3_QWEN_BIN", "qwen"),
		Args:    args,
		Env:     req.Env,
		Workdir: req.Workdir,
	}, nil
}

type envelope struct {
	Type      string          `json:"type"`
	Subtype   string          `json:"subtype"`
	SessionID string          `json:"session_id"`
	IsError   bool            `json:"is_error"`
	Result    string          `json:"result"`
	Error     json.RawMessage `json:"error"`
	Event     struct {
		Type  string `json:"type"`
		Index int    `json:"index"`
		Delta struct {
			Type     string `json:"type"`
			Text     string `json:"text"`
			Thinking string `json:"thinking"`
		} `json:"delta"`
		ContentBlock contentBlock `json:"content_block"`
	} `json:"event"`
	Message struct {
		Role    string         `json:"role"`
		Content []contentBlock `json:"content"`
	} `json:"message"`
}

type contentBlock struct {
	Type      string         `json:"type"`
	ID        string         `json:"id"`
	Name      string         `json:"name"`
	Text      string         `json:"text"`
	Input     map[string]any `json:"input"`
	ToolUseID string         `json:"tool_use_id"`
	IsError   bool           `json:"is_error"`
	Content   any            `json:"content"`
}

// Parse interprets one Qwen stream-json record.
func Parse(data string) providers.StreamEvent {
	var native envelope
	if err := json.Unmarshal([]byte(data), &native); err != nil || native.Type == "" {
		return providers.StreamEvent{}
	}
	event := providers.StreamEvent{Recognized: true, Continuation: native.SessionID}
	switch native.Type {
	case "stream_event":
		if native.Event.Type == "content_block_delta" && native.Event.Delta.Type == "text_delta" && native.Event.Delta.Text != "" {
			event.Text = append(event.Text, providers.TextFragment{ID: "agent", Delta: native.Event.Delta.Text})
		}
		// Qwen Code streams thinking as Claude Code does.
		if native.Event.Type == "content_block_delta" && native.Event.Delta.Type == "thinking_delta" && native.Event.Delta.Thinking != "" {
			event.Reasoning = append(event.Reasoning, providers.ReasoningFragment{
				ID: fmt.Sprintf("thinking-%d", native.Event.Index), Delta: native.Event.Delta.Thinking,
			})
		}
		if native.Event.Type == "content_block_start" && native.Event.ContentBlock.Type == "tool_use" {
			block := native.Event.ContentBlock
			event.Activities = append(event.Activities, toolActivity("qwen:"+block.ID, block.Name, block.Input, "running"))
		}
	case "assistant":
		if text := messageText(native.Message.Role, native.Message.Content); text != "" {
			event.Text = append(event.Text, providers.TextFragment{ID: "agent", Text: text, Complete: true})
		}
		event.Activities = append(event.Activities, messageActivities("qwen:", native.Message.Content)...)
	case "user":
		event.Activities = append(event.Activities, messageActivities("qwen:", native.Message.Content)...)
	case "result":
		if native.Result != "" {
			event.Text = append(event.Text, providers.TextFragment{ID: "agent", Text: native.Result, Complete: true, Summary: true})
		}
		if native.IsError {
			detail := firstNonEmpty(errorDetail(native.Error), native.Result, native.Subtype)
			if detail == "" {
				event.Err = fmt.Errorf("qwen result failed")
			} else {
				event.Err = fmt.Errorf("qwen result failed: %s", detail)
			}
		}
	}
	return event
}

func messageText(role string, blocks []contentBlock) string {
	if role != "" && role != "assistant" {
		return ""
	}
	text := ""
	for _, block := range blocks {
		if block.Type == "" || block.Type == "text" {
			text += block.Text
		}
	}
	return text
}

func messageActivities(prefix string, blocks []contentBlock) []providers.Activity {
	var activities []providers.Activity
	for _, block := range blocks {
		switch block.Type {
		case "tool_use":
			activities = append(activities, toolActivity(prefix+block.ID, block.Name, block.Input, "running"))
		case "tool_result":
			status := "completed"
			if block.IsError {
				status = "failed"
			}
			activities = append(activities, providers.Activity{ID: prefix + block.ToolUseID, Status: status, Detail: boundedDetail(block.Content)})
		}
	}
	return activities
}

func commandPath(req providers.Request, envKey, fallback string) string {
	if req.CommandPath != "" {
		return req.CommandPath
	}
	if value := os.Getenv(envKey); value != "" {
		return value
	}
	return fallback
}

func rejectManagedArgs(args []string, names ...string) error {
	for _, arg := range args {
		for _, name := range names {
			if arg == name || strings.HasPrefix(arg, name+"=") {
				return fmt.Errorf("provider transport flag %q is managed by a3", arg)
			}
		}
	}
	return nil
}

func toolActivity(id, name string, input map[string]any, status string) providers.Activity {
	kind := classifyTool(name)
	label := firstString(input, "command", "file_path", "path", "query", "url", "prompt")
	if label == "" {
		label = name
	}
	detail := ""
	if len(input) > 0 {
		detail = boundedDetail(input)
	}
	return providers.Activity{ID: id, Kind: kind, Status: status, Label: label, Detail: detail, Tool: name}
}

func classifyTool(name string) string {
	name = strings.ToLower(name)
	switch {
	case containsAny(name, "bash", "shell", "command", "exec"):
		return "command"
	case containsAny(name, "edit", "write", "patch", "file_change"):
		return "file-change"
	case containsAny(name, "websearch", "web_search", "webfetch", "web_fetch"):
		return "web-search"
	case containsAny(name, "task", "agent", "delegate"):
		return "delegated-agent"
	case strings.Contains(name, "image"):
		return "image"
	default:
		return "tool"
	}
}

func containsAny(value string, values ...string) bool {
	for _, candidate := range values {
		if strings.Contains(value, candidate) {
			return true
		}
	}
	return false
}

func firstString(values map[string]any, keys ...string) string {
	for _, key := range keys {
		if value, ok := values[key].(string); ok && value != "" {
			return value
		}
	}
	return ""
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

func boundedDetail(value any) string {
	if value == nil {
		return ""
	}
	var detail string
	if text, ok := value.(string); ok {
		detail = text
	} else if encoded, err := json.Marshal(value); err == nil {
		detail = string(encoded)
	}
	if len(detail) <= maxActivityDetailBytes {
		return detail
	}
	end := maxActivityDetailBytes
	for end > 0 && !utf8.ValidString(detail[:end]) {
		end--
	}
	return detail[:end] + "…"
}

func errorDetail(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var message string
	if json.Unmarshal(raw, &message) == nil {
		return message
	}
	var object struct {
		Message string `json:"message"`
		Error   string `json:"error"`
	}
	if json.Unmarshal(raw, &object) == nil {
		if detail := firstNonEmpty(object.Message, object.Error); detail != "" {
			return detail
		}
	}
	var value any
	if json.Unmarshal(raw, &value) == nil {
		return boundedDetail(value)
	}
	return ""
}
