package a3

import (
	"context"
	"errors"
	"strings"
	"time"
)

// TaskRequest starts a named run.
//
// Names are persisted in run state so callers can list and distinguish runs
// that came from task orchestration rather than one-off requests.
type TaskRequest struct {
	// Name is the task label persisted in run state.
	Name string
	// Request is the provider request to run under Name.
	Request Request
}

// Task is a named running request.
//
// It embeds Run, so streaming, sending input, waiting, and stopping all use the
// same methods as ordinary jobs.
type Task struct {
	// Run is the live provider process for this task.
	*Run
}

// TaskInfo is the persisted summary returned by ListTasks.
//
// It mirrors RunInfo but only includes runs started through StartTask.
type TaskInfo struct {
	// ID is the a3-job-prefixed durable run identifier.
	ID string `json:"id"`
	// Name is the task label supplied to StartTask.
	Name string `json:"name"`
	// Provider is the provider used by the task.
	Provider Provider `json:"provider"`
	// Workdir is the provider process working directory.
	Workdir string `json:"workdir"`
	// StartedAt is when the task first entered state.
	StartedAt time.Time `json:"started_at"`
	// UpdatedAt is when this task state snapshot was last written.
	UpdatedAt time.Time `json:"updated_at"`
	// PID is the provider process ID.
	PID int `json:"pid"`
	// PGID is the provider process group ID.
	PGID int `json:"pgid"`
	// Status is the persisted lifecycle status, such as running or exited.
	Status string `json:"status"`
	// Conversation is the provider continuation state recorded for the task.
	Conversation ConversationID `json:"conversation"`
}

// StartTask starts a named request and persists the task name in run state.
func (c *Client) StartTask(ctx context.Context, req TaskRequest) (*Task, error) {
	name := strings.TrimSpace(req.Name)
	if name == "" {
		return nil, errors.New("task name is required")
	}
	run, err := c.start(ctx, req.Request, name)
	if err != nil {
		return nil, err
	}
	return &Task{Run: run}, nil
}

// ListTasks reads persisted state for runs started through StartTask.
func ListTasks(stateDir string) ([]TaskInfo, error) {
	runs, err := ListRuns(stateDir)
	if err != nil {
		return nil, err
	}
	tasks := make([]TaskInfo, 0, len(runs))
	for _, run := range runs {
		if run.Name == "" {
			continue
		}
		tasks = append(tasks, TaskInfo{
			ID:           run.ID,
			Name:         run.Name,
			Provider:     run.Provider,
			Workdir:      run.Workdir,
			StartedAt:    run.StartedAt,
			UpdatedAt:    run.UpdatedAt,
			PID:          run.PID,
			PGID:         run.PGID,
			Status:       run.Status,
			Conversation: run.Conversation,
		})
	}
	return tasks, nil
}
