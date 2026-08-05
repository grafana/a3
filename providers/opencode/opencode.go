// Package opencode implements OpenCode command construction and JSON parsing.
package opencode

import (
	"encoding/json"

	"github.com/grafana/a3/providers"
	"github.com/grafana/a3/providers/internal/providerutil"
)

// Build returns the OpenCode CLI command for req.
func Build(req providers.Request) (providers.CommandSpec, error) {
	if err := providerutil.RejectManagedArgs(req.ExtraArgs, "--format"); err != nil {
		return providers.CommandSpec{}, err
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
		Path:    providerutil.CommandPath(req, "A3_OPENCODE_BIN", "opencode"),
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
		activity := providerutil.ToolActivity("opencode:"+id, native.Part.Tool, native.Part.State.Input, "running")
		event.Activities = append(event.Activities, activity)
		activity.Status = providerutil.NormalizeStatus(native.Part.State.Status)
		activity.Detail = providerutil.BoundedDetail(providerutil.FirstNonEmpty(native.Part.State.Error, native.Part.State.Output))
		event.Activities = append(event.Activities, activity)
	}
	return event
}
