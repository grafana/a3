// Package opencode implements OpenCode command construction and JSON parsing.
package opencode

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/grafana/a3/internal/providers"
)

// Build returns the OpenCode CLI command for req.
func Build(req providers.Request) (providers.CommandSpec, error) {
	if err := rejectManagedArgs(req.ExtraArgs, "--format"); err != nil {
		return providers.CommandSpec{}, err
	}
	if len(req.Skills.ExtraRoots) > 0 {
		return providers.CommandSpec{}, fmt.Errorf("%w: OpenCode process-local extra skill roots are unavailable", providers.ErrSkillPolicyUnsupported)
	}
	if req.Skills.Mode != "" && !req.Skills.AllowModelOnly {
		return providers.CommandSpec{}, fmt.Errorf("%w: OpenCode skill permissions are model-only; set AllowModelOnly to opt in", providers.ErrSkillPolicyUnsupported)
	}
	args := []string{"run"}
	if req.Continuation != "" {
		args = append(args, "--session", req.Continuation)
	}
	args = append(args, "--format", "json")
	args = append(args, req.ExtraArgs...)
	if req.Prompt != "" {
		args = append(args, "--", req.Prompt)
	}
	return providers.CommandSpec{
		Path:    commandPath(req, "A3_OPENCODE_BIN", "opencode"),
		Args:    args,
		Env:     req.Env,
		Workdir: req.Workdir,
	}, nil
}

type envelope struct {
	Type      string `json:"type"`
	SessionID string `json:"sessionID"`
	Text      string `json:"text"`
	Part      struct {
		ID     string `json:"id"`
		CallID string `json:"callID"`
		Type   string `json:"type"`
		Text   string `json:"text"`
		Tool   string `json:"tool"`
		State  struct {
			Status string         `json:"status"`
			Input  map[string]any `json:"input"`
			Output string         `json:"output"`
			Error  string         `json:"error"`
		} `json:"state"`
	} `json:"part"`
}

// Parse interprets one OpenCode JSON record.
func Parse(data string) providers.StreamEvent {
	var native envelope
	if err := json.Unmarshal([]byte(data), &native); err != nil || native.Type == "" {
		return providers.StreamEvent{}
	}
	event := providers.StreamEvent{Recognized: true, Continuation: native.SessionID}
	if native.Type == "text" {
		text := native.Text
		if text == "" {
			text = native.Part.Text
		}
		if text != "" {
			event.Text = append(event.Text, providers.TextFragment{ID: native.Part.ID, Text: text, Complete: true})
		}
	}
	if native.Type == "tool_use" || native.Part.Type == "tool" {
		id := native.Part.ID
		if id == "" {
			id = native.Part.CallID
		}
		activity := toolActivity("opencode:"+id, native.Part.Tool, native.Part.State.Input, "running")
		event.Activities = append(event.Activities, activity)
		activity.Status = terminalStatus(native.Part.State.Status)
		detail := firstNonEmpty(native.Part.State.Error, native.Part.State.Output)
		activity.Detail = providers.BoundedActivityDetail(detail)
		event.Activities = append(event.Activities, activity)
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
		ID:        id,
		Name:      name,
		Status:    status,
		Input:     input,
		SkillTool: "skill",
	})
}

func terminalStatus(status string) string {
	switch strings.ToLower(status) {
	case "error", "failed":
		return "failed"
	case "cancelled", "canceled", "stopped", "aborted":
		return "stopped"
	default:
		return "completed"
	}
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}
