// Package pi implements Pi command construction, JSONL parsing, and RPC runtime.
package pi

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"unicode/utf8"

	"github.com/grafana/a3/internal/providers"
)

const maxActivityDetailBytes = 2048

// Build returns the Pi CLI command for req.
func Build(req providers.Request) (providers.CommandSpec, error) {
	for _, arg := range req.ExtraArgs {
		if arg == "--mode" || strings.HasPrefix(arg, "--mode=") || arg == "--print" || strings.HasPrefix(arg, "--print=") || arg == "-p" {
			return providers.CommandSpec{}, fmt.Errorf("pi transport flag %q is managed by a3", arg)
		}
	}
	args := []string{"--mode", "rpc"}
	if req.Continuation != "" {
		args = append(args, "--session", req.Continuation)
	}
	args = append(args, req.ExtraArgs...)
	return providers.CommandSpec{
		Path:    commandPath(req, "A3_PI_BIN", "pi"),
		Args:    args,
		Env:     req.Env,
		Workdir: req.Workdir,
	}, nil
}

type envelope struct {
	Type                  string         `json:"type"`
	ToolCallID            string         `json:"toolCallId"`
	ToolName              string         `json:"toolName"`
	Args                  map[string]any `json:"args"`
	IsError               bool           `json:"isError"`
	AssistantMessageEvent struct {
		Type  string `json:"type"`
		Text  string `json:"text"`
		Delta string `json:"delta"`
	} `json:"assistantMessageEvent"`
	Message struct {
		Role    string `json:"role"`
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	} `json:"message"`
}

// Parse interprets one Pi JSONL RPC event.
func Parse(data string) providers.StreamEvent {
	var native envelope
	if err := json.Unmarshal([]byte(data), &native); err != nil || native.Type == "" {
		return providers.StreamEvent{}
	}
	event := providers.StreamEvent{Recognized: true}
	switch native.Type {
	case "message_update":
		text := native.AssistantMessageEvent.Text
		if text == "" {
			text = native.AssistantMessageEvent.Delta
		}
		if text != "" && (native.AssistantMessageEvent.Type == "text_delta" || native.AssistantMessageEvent.Type == "text_start") {
			event.Text = append(event.Text, providers.TextFragment{ID: "agent", Delta: text})
		}
	case "message_end":
		if native.Message.Role != "" && native.Message.Role != "assistant" {
			break
		}
		text := ""
		for _, block := range native.Message.Content {
			if block.Type == "" || block.Type == "text" {
				text += block.Text
			}
		}
		if text != "" {
			event.Text = append(event.Text, providers.TextFragment{ID: "agent", Text: text, Complete: true})
		}
	case "tool_execution_start":
		event.Activities = append(event.Activities, toolActivity("pi:"+native.ToolCallID, native.ToolName, native.Args, "running"))
	case "tool_execution_end":
		status := "completed"
		if native.IsError {
			status = "failed"
		}
		event.Activities = append(event.Activities, toolActivity("pi:"+native.ToolCallID, native.ToolName, nil, status))
	}
	return event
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
	return providers.Activity{ID: id, Kind: kind, Status: status, Label: label, Detail: detail}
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
