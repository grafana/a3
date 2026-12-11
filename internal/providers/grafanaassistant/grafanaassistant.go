// Package grafanaassistant implements Grafana Assistant command construction
// and gcx JSON stream parsing.
package grafanaassistant

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/grafana/a3/internal/providers"
)

const defaultAgentID = "grafana_assistant_cli"

// Build returns the gcx command for one Grafana Assistant prompt.
func Build(req providers.Request) (providers.CommandSpec, error) {
	if err := rejectManagedArgs(req.ExtraArgs,
		"--agent", "--agent-id", "--json", "--no-stream", "--continue", "--context-id", "--",
	); err != nil {
		return providers.CommandSpec{}, err
	}

	args := []string{"assistant", "prompt", "--agent-id", defaultAgentID, "--json"}
	if req.Continuation != "" {
		args = append(args, "--context-id", req.Continuation)
	}
	args = append(args, req.ExtraArgs...)
	args = append(args, "--", req.Prompt)
	return providers.CommandSpec{
		Path:    commandPath(req),
		Args:    args,
		Env:     req.Env,
		Workdir: req.Workdir,
	}, nil
}

type envelope struct {
	Type      string          `json:"type"`
	Event     string          `json:"event"`
	TaskID    string          `json:"taskId"`
	ContextID string          `json:"contextId"`
	State     string          `json:"state"`
	Text      string          `json:"text"`
	OK        *bool           `json:"ok"`
	Error     json.RawMessage `json:"error"`
}

type errorEnvelope struct {
	Summary string `json:"summary"`
	Details string `json:"details"`
	Reason  string `json:"reason"`
}

// Parse interprets one gcx Assistant NDJSON record. It accepts gcx's stable
// explicit --json events as well as the versioned agent envelopes so ambient
// configuration and pre-stream failures never leak machine JSON into text.
func Parse(data string) providers.StreamEvent {
	var native envelope
	if err := json.Unmarshal([]byte(data), &native); err != nil {
		return providers.StreamEvent{}
	}

	if native.Type == "" {
		detail := errorDetail(native.Error)
		if detail == "" {
			return providers.StreamEvent{}
		}
		return failedEvent("gcx failed: " + detail)
	}

	event := providers.StreamEvent{Recognized: true, Continuation: native.ContextID}
	kind := native.Type
	if native.Type == "gcx.stream_event" {
		kind = native.Event
	}

	switch kind {
	case "message":
		if native.Text != "" {
			event.Text = append(event.Text, providers.TextFragment{
				ID: native.TaskID, Text: native.Text, Complete: true,
			})
		}
	case "status":
		switch native.State {
		case "failed":
			event.Err = assistantError("task failed", errorDetail(native.Error))
		case "canceled":
			event.Err = assistantError("task canceled", errorDetail(native.Error))
		}
	case "error":
		event.Err = assistantError("request failed", errorDetail(native.Error))
	case "gcx.error":
		event.Err = assistantError("gcx failed", errorDetail(native.Error))
	case "gcx.stream_end":
		if native.OK != nil && !*native.OK {
			event.Err = assistantError("gcx stream failed", errorDetail(native.Error))
		}
	}
	return event
}

func commandPath(req providers.Request) string {
	if req.CommandPath != "" {
		return req.CommandPath
	}
	if value := os.Getenv("A3_GCX_BIN"); value != "" {
		return value
	}
	return "gcx"
}

func rejectManagedArgs(args []string, names ...string) error {
	for _, arg := range args {
		for _, name := range names {
			if arg == name || strings.HasPrefix(arg, name+"=") {
				return fmt.Errorf("grafana-assistant transport flag %q is managed by a3", arg)
			}
		}
	}
	return nil
}

func errorDetail(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	var detail errorEnvelope
	if json.Unmarshal(raw, &detail) != nil {
		return ""
	}
	for _, value := range []string{detail.Summary, detail.Details, detail.Reason} {
		if value != "" {
			return value
		}
	}
	return ""
}

func assistantError(fallback, detail string) error {
	if detail == "" {
		return fmt.Errorf("grafana assistant %s", fallback)
	}
	return fmt.Errorf("grafana assistant %s: %s", fallback, detail)
}

func failedEvent(message string) providers.StreamEvent {
	return providers.StreamEvent{Recognized: true, Err: fmt.Errorf("grafana assistant %s", message)}
}
