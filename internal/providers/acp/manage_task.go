package acp

import (
	"encoding/json"
	"regexp"
	"strings"

	acpsdk "github.com/coder/acp-go-sdk"

	"github.com/grafana/a3/internal/providers"
)

const maxTaskLabelRunes = 50

var backgroundTaskIDPattern = regexp.MustCompile(`Tool is running as a background task with task id:\s*([A-Za-z0-9-]+/task-\d+|task-\d+)`)

var rawOutputTextFields = []string{
	"combinedOutput",
	"combined_output",
	"formatted_output",
	"formattedOutput",
	"output",
	"stdout",
	"content",
	"text",
	"message",
	"error",
}

func isMCPToolMeta(meta map[string]any) bool {
	if meta == nil {
		return false
	}
	isMCP, _ := meta["is_mcp_tool_call"].(bool)
	return isMCP
}

func isManageTaskTitle(title string) bool {
	trimmed := strings.TrimSuffix(strings.TrimSpace(title), "?")
	switch trimmed {
	case "Run manage_task", "Running manage_task", providers.ManageTaskTool:
		return true
	default:
		return false
	}
}

func compactTaskSummary(text string) string {
	fields := strings.Fields(text)
	if len(fields) == 0 {
		return ""
	}
	compact := strings.Join(fields, " ")
	runes := []rune(compact)
	if len(runes) <= maxTaskLabelRunes {
		return compact
	}
	return strings.TrimSpace(string(runes[:maxTaskLabelRunes-1])) + "…"
}

func taskSourceSummary(label string, rawInput any) string {
	if input, ok := rawInput.(map[string]any); ok {
		for _, key := range []string{"CommandLine", "command_line", "commandLine", "command", "toolSummary", "Description"} {
			if value, ok := input[key].(string); ok {
				if summary := compactTaskSummary(value); summary != "" {
					return summary
				}
			}
		}
	}
	trimmed := strings.TrimSpace(label)
	switch strings.ToLower(trimmed) {
	case "", "run_command", "run command", "running command", "run schedule", "running schedule", "run run_workflow", "running run_workflow":
		return ""
	}
	return compactTaskSummary(trimmed)
}

func (r *Runtime) observeBackgroundTask(id, callLabel string, rawInput any, output string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if summary := taskSourceSummary(callLabel, rawInput); summary != "" {
		if r.taskSourceLabels == nil {
			r.taskSourceLabels = make(map[string]string)
		}
		if _, exists := r.taskSourceLabels[id]; !exists {
			r.taskSourceLabels[id] = summary
		}
	}
	if output == "" {
		return
	}
	match := backgroundTaskIDPattern.FindStringSubmatch(output)
	if match == nil {
		return
	}
	taskID := match[1]
	summary := r.taskSourceLabels[id]
	if summary == "" {
		summary = taskSourceSummary(callLabel, rawInput)
	}
	if summary == "" {
		return
	}
	if r.backgroundTasks == nil {
		r.backgroundTasks = make(map[string]string)
	}
	r.backgroundTasks[taskID] = summary
	if short := providers.ShortTaskID(taskID); short != "" {
		r.backgroundTasks[short] = summary
	}
}

// refineManageTask replaces Antigravity's raw "Run manage_task" title with an
// action-specific tool name and concise target label while preserving them
// across later ToolCallUpdate frames that omit rawInput.
func (r *Runtime) refineManageTask(id string, call Activity, rawInput any, meta map[string]any) Activity {
	r.mu.Lock()
	defer r.mu.Unlock()

	if isMCPToolMeta(meta) {
		if r.mcpToolCalls == nil {
			r.mcpToolCalls = make(map[string]bool)
		}
		r.mcpToolCalls[id] = true
		delete(r.manageTaskCalls, id)
		return call
	}
	if r.mcpToolCalls[id] {
		return call
	}

	existing, tracked := r.manageTaskCalls[id]
	if !tracked && !isManageTaskTitle(call.Label) {
		return call
	}
	if action, taskID, ok := providers.ManageTaskInput(rawInput); ok {
		call.Kind = "tool"
		call.Tool, call.Label = providers.FormatManageTask(action, taskID, r.backgroundTasks)
		if r.manageTaskCalls == nil {
			r.manageTaskCalls = make(map[string]Activity)
		}
		r.manageTaskCalls[id] = call
		r.toolCalls[id] = call
		return call
	}
	if tracked {
		return existing
	}
	call.Kind = "tool"
	call.Tool, call.Label = providers.FormatManageTask("", "", nil)
	if r.manageTaskCalls == nil {
		r.manageTaskCalls = make(map[string]Activity)
	}
	r.manageTaskCalls[id] = call
	r.toolCalls[id] = call
	return call
}

func (r *Runtime) manageTaskPermissionPrompt(id, title string, rawInput any, meta map[string]any) string {
	r.mu.Lock()
	if isMCPToolMeta(meta) {
		if id != "" {
			if r.mcpToolCalls == nil {
				r.mcpToolCalls = make(map[string]bool)
			}
			r.mcpToolCalls[id] = true
		}
		r.mu.Unlock()
		return ""
	}
	if (id != "" && r.mcpToolCalls[id]) || !isManageTaskTitle(title) {
		r.mu.Unlock()
		return ""
	}
	action, taskID, _ := providers.ManageTaskInput(rawInput)
	target := providers.FormatManageTaskTarget(taskID, r.backgroundTasks)
	r.mu.Unlock()
	switch strings.ToLower(action) {
	case "list":
		return "List background tasks"
	case "status":
		if target != "" {
			return "Check task " + target
		}
		return "Check background task status"
	case "kill":
		if target != "" {
			return "Stop task " + target
		}
		return "Stop background task"
	case "send_input":
		if target != "" {
			return "Send input to task " + target
		}
		return "Send input to background task"
	default:
		return "Manage background tasks"
	}
}

func toolCallContentText(content []acpsdk.ToolCallContent) string {
	var parts []string
	for _, entry := range content {
		if entry.Content == nil {
			continue
		}
		if text := strings.TrimSpace(contentBlockText(entry.Content.Content)); text != "" {
			parts = append(parts, text)
		}
	}
	return strings.Join(parts, "\n")
}

func rawOutputDetail(raw any) string {
	if raw == nil {
		return ""
	}
	switch value := raw.(type) {
	case string:
		return strings.TrimSpace(value)
	case map[string]any:
		for _, key := range rawOutputTextFields {
			if text, ok := value[key].(string); ok {
				if trimmed := strings.TrimSpace(text); trimmed != "" {
					return trimmed
				}
			}
		}
		if len(value) == 0 {
			return ""
		}
		encoded, err := json.Marshal(value)
		if err != nil || string(encoded) == "null" || string(encoded) == "{}" {
			return ""
		}
		return string(encoded)
	default:
		encoded, err := json.Marshal(raw)
		if err != nil || string(encoded) == "null" {
			return ""
		}
		return string(encoded)
	}
}

func toolCallOutputText(content []acpsdk.ToolCallContent, rawOutput any) string {
	if text := toolCallContentText(content); text != "" {
		return text
	}
	return rawOutputDetail(rawOutput)
}
