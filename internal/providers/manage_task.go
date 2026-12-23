package providers

import (
	"cmp"
	"strings"
)

const (
	ManageTaskTool          = "manage_task"
	ManageTaskListTool      = "manage_task:list"
	ManageTaskStatusTool    = "manage_task:status"
	ManageTaskKillTool      = "manage_task:kill"
	ManageTaskSendInputTool = "manage_task:send_input"
)

// ShortTaskID drops a leading conversation UUID prefix such as
// "<uuid>/task-76" -> "task-76".
func ShortTaskID(taskID string) string {
	trimmed := strings.TrimSpace(taskID)
	if trimmed == "" {
		return ""
	}
	if i := strings.LastIndex(trimmed, "/"); i >= 0 && i+1 < len(trimmed) {
		return trimmed[i+1:]
	}
	return trimmed
}

// ManageTaskInput extracts Action and TaskId from a manage_task input map.
func ManageTaskInput(rawInput any) (action, taskID string, ok bool) {
	input, isMap := rawInput.(map[string]any)
	if !isMap {
		return "", "", false
	}
	action, _ = input["Action"].(string)
	if action == "" {
		action, _ = input["action"].(string)
	}
	taskID, _ = input["TaskId"].(string)
	if taskID == "" {
		taskID, _ = input["taskId"].(string)
	}
	if taskID == "" {
		taskID, _ = input["task_id"].(string)
	}
	action = strings.TrimSpace(action)
	taskID = strings.TrimSpace(taskID)
	return action, taskID, action != "" || taskID != ""
}

// FormatManageTaskTarget pairs a shortened task ID with a remembered command or
// workflow summary when known.
func FormatManageTaskTarget(taskID string, taskLabels map[string]string) string {
	short := ShortTaskID(taskID)
	if short == "" {
		return ""
	}
	summary := taskLabels[taskID]
	if summary == "" {
		summary = taskLabels[short]
	}
	if summary == "" || summary == short {
		return short
	}
	return short + " · " + summary
}

// FormatManageTask returns the normalized tool identifier and concise row label
// for a manage_task call.
func FormatManageTask(action, taskID string, taskLabels map[string]string) (tool, label string) {
	target := FormatManageTaskTarget(taskID, taskLabels)
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "list":
		return ManageTaskListTool, "background tasks"
	case "status":
		return ManageTaskStatusTool, cmp.Or(target, "background task")
	case "kill":
		return ManageTaskKillTool, cmp.Or(target, "background task")
	case "send_input":
		return ManageTaskSendInputTool, cmp.Or(target, "background task")
	default:
		return ManageTaskTool, cmp.Or(target, "background tasks")
	}
}
