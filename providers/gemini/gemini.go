// Package gemini implements Gemini CLI command construction and stream parsing.
package gemini

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/grafana/a3/providers"
	"github.com/grafana/a3/providers/internal/providerutil"
)

// Build returns the Gemini CLI command for req.
func Build(req providers.Request) (providers.CommandSpec, error) {
	if err := providerutil.RejectManagedArgs(req.ExtraArgs, "--output-format", "-o"); err != nil {
		return providers.CommandSpec{}, err
	}
	args := []string{}
	if req.Prompt != "" {
		args = append(args, "--prompt", req.Prompt)
	}
	if req.Continuation != "" {
		args = append(args, "--resume", req.Continuation)
	}
	args = append(args, "--output-format", "stream-json")
	args = append(args, req.ExtraArgs...)
	return providers.CommandSpec{
		Path:    providerutil.CommandPath(req, "A3_GEMINI_BIN", "gemini"),
		Args:    args,
		Env:     req.Env,
		Workdir: req.Workdir,
	}, nil
}

type envelope struct {
	Type       string          `json:"type"`
	SessionID  string          `json:"session_id"`
	Role       string          `json:"role"`
	Content    json.RawMessage `json:"content"`
	Delta      bool            `json:"delta"`
	ToolID     string          `json:"tool_id"`
	ToolName   string          `json:"tool_name"`
	Parameters map[string]any  `json:"parameters"`
	Status     string          `json:"status"`
	Result     string          `json:"result"`
	Error      json.RawMessage `json:"error"`
}

// Parse interprets one Gemini stream-json record.
func Parse(data string) providers.StreamEvent {
	var native envelope
	if err := json.Unmarshal([]byte(data), &native); err != nil || native.Type == "" {
		return providers.StreamEvent{}
	}
	event := providers.StreamEvent{Recognized: true, Continuation: native.SessionID}
	switch native.Type {
	case "message":
		if native.Role != "assistant" {
			break
		}
		text := contentText(native.Content)
		if text == "" {
			break
		}
		fragment := providers.TextFragment{ID: "agent", Text: text, Complete: true}
		if native.Delta {
			fragment.Text, fragment.Complete, fragment.Delta = "", false, text
		}
		event.Text = append(event.Text, fragment)
	case "tool_use":
		event.Activities = append(event.Activities, providerutil.ToolActivity("gemini:"+native.ToolID, native.ToolName, native.Parameters, "running"))
	case "tool_result":
		status := "completed"
		if strings.EqualFold(native.Status, "error") {
			status = "failed"
		}
		event.Activities = append(event.Activities, providers.Activity{ID: "gemini:" + native.ToolID, Status: status})
	case "result":
		if native.Result != "" {
			event.Text = append(event.Text, providers.TextFragment{ID: "agent", Text: native.Result, Complete: true, Summary: true})
		}
		if strings.EqualFold(native.Status, "error") {
			detail := providerutil.FirstNonEmpty(providerutil.ErrorDetail(native.Error), native.Result)
			if detail == "" {
				event.Err = fmt.Errorf("gemini result failed")
			} else {
				event.Err = fmt.Errorf("gemini result failed: %s", detail)
			}
		}
	}
	return event
}

func contentText(raw json.RawMessage) string {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &blocks) != nil {
		return ""
	}
	for _, block := range blocks {
		if block.Type == "" || block.Type == "text" {
			text += block.Text
		}
	}
	return text
}
