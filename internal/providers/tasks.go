package providers

import (
	"encoding/json"
	"strings"
	"unicode/utf8"
)

// The agent's task list, provider-neutral: Claude Code's TodoWrite, Codex's
// plan updates, an ACP agent's plan and Cursor's to-dos are each a "tasks"
// activity whose detail is the list as JSON.
//

// TaskListKind is the activity kind of an agent's task list.
const TaskListKind = "tasks"

const (
	maxTaskSteps    = 50
	maxTaskTextRune = 200
)

// The statuses of a task step.
const (
	TaskPending   = "pending"
	TaskRunning   = "running"
	TaskCompleted = "completed"
)

// TaskStep is one step of an agent's task list.
type TaskStep struct {
	Text   string `json:"text"`
	Status string `json:"status"`
}

// TaskStatus maps a provider's step status to pending, running or completed,
// and reports false for a step the list drops, such as a cancelled one.
func TaskStatus(status string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "completed", "complete", "done":
		return TaskCompleted, true
	case "in_progress", "inprogress", "in-progress", "running", "active":
		return TaskRunning, true
	case "cancelled", "canceled":
		return "", false
	default:
		return TaskPending, true
	}
}

// TaskListActivity is the list as a tasks activity, labelled by its running
// step, else its first pending one; false for an empty list. It keeps up to
// 50 steps of up to 200 characters each. A CLI that reports the list as a
// tool call keeps the call's ID and status, so its result pairs with it.
func TaskListActivity(id, status string, steps []TaskStep) (Activity, bool) {
	kept := make([]TaskStep, 0, min(len(steps), maxTaskSteps))
	for _, step := range steps {
		text := strings.TrimSpace(step.Text)
		if text == "" {
			continue
		}
		if utf8.RuneCountInString(text) > maxTaskTextRune {
			text = string([]rune(text)[:maxTaskTextRune-1]) + "…"
		}
		kept = append(kept, TaskStep{Text: text, Status: step.Status})
		if len(kept) == maxTaskSteps {
			break
		}
	}
	if len(kept) == 0 {
		return Activity{}, false
	}
	label := ""
	for _, step := range kept {
		if step.Status == TaskRunning {
			label = step.Text
			break
		}
	}
	if label == "" {
		for _, step := range kept {
			if step.Status == TaskPending {
				label = step.Text
				break
			}
		}
	}
	if label == "" {
		label = "All tasks done"
	}
	detail, err := json.Marshal(kept)
	if err != nil {
		return Activity{}, false
	}
	return Activity{ID: id, Kind: TaskListKind, Status: status, Label: label, Detail: string(detail)}, true
}
