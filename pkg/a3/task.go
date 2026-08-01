package a3

import (
	"context"
	"errors"
	"strings"
	"time"
)

// TaskRequest starts a named process.
//
// Names are persisted in process state so callers can list and distinguish processes
// that came from task orchestration rather than one-off requests.
type TaskRequest struct {
	// Name is the task label persisted in process state.
	Name string
	// Request is the provider request to run under Name.
	Request Request
}

// Task is a named running request.
//
// It embeds Process, so streaming, sending input, waiting, and stopping all use the
// same methods as ordinary processes.
type Task struct {
	// Process is the live provider process for this task.
	*Process
}

// TaskInfo is the persisted summary returned by ListTasks.
//
// It mirrors ProcessInfo but only includes processes started through StartTask.
type TaskInfo struct {
	// ID is the durable process identifier.
	//
	// Process IDs look like a3-process-YYYYMMDDTHHMMSS-xxxxxxxxxxxx, where the
	// timestamp is UTC and the suffix is 12 lowercase hex characters.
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

// StartTask starts a named request and persists the task name in process state.
func (c *Client) StartTask(ctx context.Context, req TaskRequest) (*Task, error) {
	name := strings.TrimSpace(req.Name)
	if name == "" {
		return nil, errors.New("task name is required")
	}
	process, err := c.start(ctx, req.Request, name)
	if err != nil {
		return nil, err
	}
	return &Task{Process: process}, nil
}

// ListTasks reads persisted state for processes started through StartTask.
func ListTasks(stateDir string) ([]TaskInfo, error) {
	processes, err := ListProcesses(stateDir)
	if err != nil {
		return nil, err
	}
	tasks := make([]TaskInfo, 0, len(processes))
	for _, process := range processes {
		if process.Name == "" {
			continue
		}
		tasks = append(tasks, TaskInfo{
			ID:           process.ID,
			Name:         process.Name,
			Provider:     process.Provider,
			Workdir:      process.Workdir,
			StartedAt:    process.StartedAt,
			UpdatedAt:    process.UpdatedAt,
			PID:          process.PID,
			PGID:         process.PGID,
			Status:       process.Status,
			Conversation: process.Conversation,
		})
	}
	return tasks, nil
}
