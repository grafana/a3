// Package claude implements Claude CLI command construction and stream parsing.
package claude

import (
	"encoding/json"
	"fmt"

	"github.com/grafana/a3/providers"
	"github.com/grafana/a3/providers/internal/providerutil"
)

// Build returns the Claude CLI command for req.
func Build(req providers.Request) (providers.CommandSpec, error) {
	if err := providerutil.RejectManagedArgs(req.ExtraArgs, "--output-format", "--verbose", "--include-partial-messages"); err != nil {
		return providers.CommandSpec{}, err
	}
	args := []string{}
	if req.Prompt != "" {
		args = append(args, "-p", req.Prompt)
	}
	if req.Continuation != "" {
		args = append(args, "--resume", req.Continuation)
	}
	args = append(args, "--output-format", "stream-json", "--verbose", "--include-partial-messages")
	args = append(args, req.ExtraArgs...)
	return providers.CommandSpec{
		Path:    providerutil.CommandPath(req, "A3_CLAUDE_BIN", "claude"),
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
		Delta struct {
			Type string `json:"type"`
			Text string `json:"text"`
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

// Parse interprets one Claude stream-json record.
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
		if native.Event.Type == "content_block_start" && native.Event.ContentBlock.Type == "tool_use" {
			block := native.Event.ContentBlock
			event.Activities = append(event.Activities, providerutil.ToolActivity("claude:"+block.ID, block.Name, block.Input, "running"))
		}
	case "assistant":
		if text := messageText(native.Message.Role, native.Message.Content); text != "" {
			event.Text = append(event.Text, providers.TextFragment{ID: "agent", Text: text, Complete: true})
		}
		event.Activities = append(event.Activities, messageActivities("claude:", native.Message.Content)...)
	case "user":
		event.Activities = append(event.Activities, messageActivities("claude:", native.Message.Content)...)
	case "result":
		if native.Result != "" {
			event.Text = append(event.Text, providers.TextFragment{ID: "agent", Text: native.Result, Complete: true, Summary: true})
		}
		if native.IsError {
			detail := providerutil.FirstNonEmpty(providerutil.ErrorDetail(native.Error), native.Result, native.Subtype)
			if detail == "" {
				event.Err = fmt.Errorf("claude result failed")
			} else {
				event.Err = fmt.Errorf("claude result failed: %s", detail)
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
			activities = append(activities, providerutil.ToolActivity(prefix+block.ID, block.Name, block.Input, "running"))
		case "tool_result":
			status := "completed"
			if block.IsError {
				status = "failed"
			}
			activities = append(activities, providers.Activity{ID: prefix + block.ToolUseID, Status: status, Detail: providerutil.BoundedDetail(block.Content)})
		}
	}
	return activities
}
