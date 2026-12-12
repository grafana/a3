// Package opencode implements OpenCode command construction and JSON parsing.
//
// Managed OpenCode conversations run the CLI as an Agent Client Protocol agent
// and are driven by the shared acp runtime. Parse remains for exact commands
// built by callers against `opencode run --format json`.
package opencode

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"unicode/utf8"

	"github.com/grafana/a3/internal/providers"
)

const maxActivityDetailBytes = 2048

// Build returns the OpenCode CLI command for req.
//
// The prompt, resumed session, and model travel over the Agent Client Protocol
// rather than argv. OpenCode's acp subcommand accepts no model flag, so the
// model is applied through the protocol instead.
func Build(req providers.Request) (providers.CommandSpec, error) {
	if err := rejectManagedArgs(req.ExtraArgs,
		"--format", "--session", "-s", "--continue", "-c", "--model", "-m", "--auto", "--prompt",
	); err != nil {
		return providers.CommandSpec{}, err
	}
	args := []string{"acp"}
	args = append(args, req.ExtraArgs...)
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
		activity.Detail = boundedDetail(firstNonEmpty(native.Part.State.Error, native.Part.State.Output))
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
	kind := classifyTool(name)
	// OpenCode's file tools name the file filePath.
	label := firstString(input, "command", "filePath", "file_path", "path", "query", "url", "prompt")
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
