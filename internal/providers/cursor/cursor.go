// Package cursor implements Cursor Agent command construction and stream parsing.
//
// Managed Cursor conversations run the CLI as an Agent Client Protocol agent and
// are driven by the shared acp runtime. Parse remains for exact commands built
// by callers against Cursor's own stream-json output.
package cursor

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"unicode/utf8"

	"github.com/grafana/a3/internal/providers"
)

const maxActivityDetailBytes = 2048

// PermissionTitle is the title of Cursor's permission prompt for an MCP tool.
func PermissionTitle(server, tool string) string {
	return server + "-" + tool + ": " + tool
}

// Build returns the Cursor Agent CLI command for req.  The prompt, resumed session, and
// model travel over the Agent Client Protocol rather than argv. Cursor exposes its ACP
// agent as a subcommand that takes no options of its own, and reads any argument after
// it as a prompt for its interactive mode, so caller arguments are global options in
// front of it.  puts them after "acp".
func Build(req providers.Request) (providers.CommandSpec, error) {
	if err := rejectManagedArgs(req.ExtraArgs,
		"-p", "--print", "-f", "--force", "--yolo", "--output-format", "--stream-partial-output", "--resume", "--continue",
	); err != nil {
		return providers.CommandSpec{}, err
	}
	args := append(append([]string(nil), req.ExtraArgs...), "acp")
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
