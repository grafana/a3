// Package cursor implements Cursor Agent command construction and stream parsing.
package cursor

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/grafana/a3/internal/providers"
)

// Build returns the Cursor Agent CLI command for req.
func Build(req providers.Request) (providers.CommandSpec, error) {
	if err := rejectManagedArgs(req.ExtraArgs, "-p", "--print", "-f", "--force", "--output-format", "--stream-partial-output", "--resume"); err != nil {
		return providers.CommandSpec{}, err
	}
	args := []string{"-p", "--force", "--output-format", "stream-json", "--stream-partial-output"}
	if req.Continuation != "" {
		args = append(args, "--resume", req.Continuation)
	}
	if req.Prompt != "" {
		args = append(args, req.Prompt)
	}
	args = append(args, req.ExtraArgs...)
	return providers.CommandSpec{
		Path:    commandPath(req, "A3_CURSOR_BIN", "cursor-agent"),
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
	CallID    string          `json:"call_id"`
	ToolCall  map[string]struct {
		Args   map[string]any `json:"args"`
		Result map[string]any `json:"result"`
	} `json:"tool_call"`
	Message struct {
		Role    string `json:"role"`
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	} `json:"message"`
}

// Parse interprets one Cursor Agent stream-json record.
func Parse(data string) providers.StreamEvent {
	var native envelope
	if err := json.Unmarshal([]byte(data), &native); err != nil || native.Type == "" {
		return providers.StreamEvent{}
	}
	event := providers.StreamEvent{Recognized: true, Continuation: native.SessionID}
	switch native.Type {
	case "assistant":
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
			event.Text = append(event.Text, providers.TextFragment{ID: "agent", Delta: text})
		}
	case "tool_call":
		for name, call := range native.ToolCall {
			status := "running"
			if native.Subtype == "completed" {
				status = "completed"
				if _, failed := call.Result["error"]; failed {
					status = "failed"
				}
			}
			event.Activities = append(event.Activities, toolActivity("cursor:"+native.CallID, name, call.Args, status))
			break
		}
	case "result":
		if native.Result != "" {
			event.Text = append(event.Text, providers.TextFragment{ID: "agent", Text: native.Result, Complete: true, Summary: true})
		}
		if native.IsError {
			detail := firstNonEmpty(errorDetail(native.Error), native.Result, native.Subtype)
			if detail == "" {
				event.Err = fmt.Errorf("cursor result failed")
			} else {
				event.Err = fmt.Errorf("cursor result failed: %s", detail)
			}
		}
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
	return providers.NormalizeToolActivity(providers.NativeToolActivity{
		ID:     id,
		Name:   name,
		Status: status,
		Input:  input,
	})
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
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
		return providers.BoundedActivityDetail(value)
	}
	return ""
}
