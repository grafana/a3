package claude

import (
	"cmp"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/grafana/a3/internal/providers"
)

// Claude Code's task list, as the reference app reads it. Claude Code 2.1
// changes the list one task at a time with TaskCreate, TaskUpdate and
// TaskList, and saves each task as <config dir>/tasks/<list ID>/<N>.json.
// After a task tool succeeds, the saved files are the whole list, also with
// the tasks of earlier turns of the session. Older versions send the whole
// list with each TodoWrite; todoActivity maps it.
//

// taskListActivityID is the ID of the session's task list: each change
// replaces it.
const taskListActivityID = "claude:tasks"

var taskTools = map[string]bool{"TaskCreate": true, "TaskUpdate": true, "TaskList": true}

var unsafeListID = regexp.MustCompile(`[^a-zA-Z0-9_-]`)

// TaskList follows the task tool calls of one Claude Code process.
type TaskList struct {
	configDir string
	listID    string
	session   string
	calls     map[string]bool
}

// NewTaskList reads the list from the folder the process uses: env holds the
// process's additions, which win over the caller's environment.
func NewTaskList(env []string) *TaskList {
	lookup := func(key string) string {
		for _, entry := range slices.Backward(env) {
			if value, ok := strings.CutPrefix(entry, key+"="); ok {
				return strings.TrimSpace(value)
			}
		}
		return strings.TrimSpace(os.Getenv(key))
	}
	configDir := lookup("CLAUDE_CONFIG_DIR")
	if configDir == "" {
		if home, err := os.UserHomeDir(); err == nil {
			configDir = filepath.Join(home, ".claude")
		}
	}
	return &TaskList{configDir: configDir, listID: lookup("CLAUDE_CODE_TASK_LIST_ID"), calls: map[string]bool{}}
}

// Observe adds the task list to a parsed record when a task tool succeeded
// in it.
func (l *TaskList) Observe(event providers.StreamEvent) providers.StreamEvent {
	if event.Continuation != "" {
		l.session = event.Continuation
	}
	changed := false
	for _, activity := range event.Activities {
		if activity.ThreadID != "" {
			continue
		}
		if taskTools[activity.Tool] {
			l.calls[activity.ID] = true
			continue
		}
		if l.calls[activity.ID] && activity.Status != "running" {
			delete(l.calls, activity.ID)
			changed = changed || activity.Status == "completed"
		}
	}
	if !changed {
		return event
	}
	steps, ok := l.read()
	if !ok {
		return event
	}
	if tasks, ok := providers.TaskListActivity(taskListActivityID, "completed", steps); ok {
		event.Activities = append(event.Activities, tasks)
	} else {
		// Every task was deleted: an empty list ends the bar.
		event.Activities = append(event.Activities, providers.Activity{
			ID: taskListActivityID, Kind: providers.TaskListKind, Status: "completed", Label: "No tasks", Detail: "[]",
		})
	}
	return event
}

type savedTask struct {
	ID       string         `json:"id"`
	Subject  string         `json:"subject"`
	Status   string         `json:"status"`
	Metadata map[string]any `json:"metadata"`
}

// read returns the saved tasks in their number order, without Claude Code's
// internal ones.
func (l *TaskList) read() ([]providers.TaskStep, bool) {
	listID := cmp.Or(l.listID, l.session)
	if l.configDir == "" || listID == "" {
		return nil, false
	}
	dir := filepath.Join(l.configDir, "tasks", unsafeListID.ReplaceAllString(listID, "-"))
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, false
	}
	type numbered struct {
		n    int
		step providers.TaskStep
	}
	var tasks []numbered
	for _, entry := range entries {
		n, err := strconv.Atoi(strings.TrimSuffix(entry.Name(), ".json"))
		if err != nil || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			continue
		}
		var task savedTask
		if json.Unmarshal(data, &task) != nil || strings.TrimSpace(task.Subject) == "" || task.Metadata["_internal"] != nil {
			continue
		}
		status, ok := providers.TaskStatus(task.Status)
		if !ok {
			continue
		}
		tasks = append(tasks, numbered{n: n, step: providers.TaskStep{Text: task.Subject, Status: status}})
	}
	slices.SortFunc(tasks, func(a, b numbered) int { return a.n - b.n })
	steps := make([]providers.TaskStep, 0, len(tasks))
	for _, task := range tasks {
		steps = append(steps, task.step)
	}
	return steps, true
}
