// Package gemini implements Gemini CLI command construction and stream parsing.
package gemini

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/grafana/a3/internal/providers"
)

// Build returns the Gemini CLI command for req.
func Build(req providers.Request) (providers.CommandSpec, error) {
	if err := rejectManagedArgs(req.ExtraArgs, "--output-format", "-o"); err != nil {
		return providers.CommandSpec{}, err
	}
	if len(req.Skills.ExtraRoots) > 0 {
		return providers.CommandSpec{}, fmt.Errorf("%w: Gemini process-local extra skill roots are unavailable", providers.ErrSkillPolicyUnsupported)
	}
	if req.Skills.Mode != "" && !req.Skills.AllowModelOnly {
		return providers.CommandSpec{}, fmt.Errorf("%w: Gemini activate_skill policies are model-only; set AllowModelOnly to opt in", providers.ErrSkillPolicyUnsupported)
	}
	if !req.Skills.IsZero() {
		for _, arg := range req.ExtraArgs {
			if arg == "--policy" || strings.HasPrefix(arg, "--policy=") ||
				arg == "--admin-policy" || strings.HasPrefix(arg, "--admin-policy=") {
				return providers.CommandSpec{}, fmt.Errorf("%w: typed Gemini policy conflicts with native policy flag %q", providers.ErrSkillPolicyUnsupported, arg)
			}
		}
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
		Path:    commandPath(req, "A3_GEMINI_BIN", "gemini"),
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
		event.Activities = append(event.Activities, toolActivity("gemini:"+native.ToolID, native.ToolName, native.Parameters, "running"))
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
			detail := firstNonEmpty(errorDetail(native.Error), native.Result)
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
		ID:        id,
		Name:      name,
		Status:    status,
		Input:     input,
		SkillTool: "activate_skill",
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
