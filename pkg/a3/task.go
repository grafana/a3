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
	Name    string
	Request Request
}

// Task is a named running request.
//
// It embeds Run, so streaming, sending input, waiting, and stopping all use the
// same methods as ordinary jobs.
type Task struct {
	*Run
}

// TaskInfo is the persisted summary returned by ListTasks.
//
// It mirrors RunInfo but only includes runs started through StartTask.
type TaskInfo struct {
	ID           string         `json:"id"`
	Name         string         `json:"name"`
	Provider     Provider       `json:"provider"`
	Workdir      string         `json:"workdir"`
	StartedAt    time.Time      `json:"started_at"`
	UpdatedAt    time.Time      `json:"updated_at"`
	PID          int            `json:"pid"`
	PGID         int            `json:"pgid"`
	Status       string         `json:"status"`
	Conversation ConversationID `json:"conversation"`
}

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
