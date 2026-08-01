package a3

import (
	"context"
	"errors"
	"strings"
	"time"
)

// TaskRequest starts a named chat.
//
// Names are persisted in chat state so callers can list and distinguish chats
// that came from task orchestration rather than one-off requests.
type TaskRequest struct {
	// Name is the task label persisted in chat state.
	Name string
	// Request is the provider request to run under Name.
	Request Request
}

// Task is a named running request.
//
// It embeds Chat, so streaming, sending input, waiting, and stopping all use the
// same methods as ordinary chats.
type Task struct {
	// Chat is the live provider process for this task.
	*Chat
}

// TaskInfo is the persisted summary returned by ListTasks.
//
// It mirrors ChatInfo but only includes chats started through StartTask.
type TaskInfo struct {
	// ID is the durable chat identifier.
	//
	// Chat IDs look like a3-chat-YYYYMMDDTHHMMSS-xxxxxxxxxxxx, where the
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

// StartTask starts a named request and persists the task name in chat state.
func (c *Client) StartTask(ctx context.Context, req TaskRequest) (*Task, error) {
	name := strings.TrimSpace(req.Name)
	if name == "" {
		return nil, errors.New("task name is required")
	}
	chat, err := c.start(ctx, req.Request, name)
	if err != nil {
		return nil, err
	}
	return &Task{Chat: chat}, nil
}

// ListTasks reads persisted state for chats started through StartTask.
func ListTasks(stateDir string) ([]TaskInfo, error) {
	chats, err := ListChats(stateDir)
	if err != nil {
		return nil, err
	}
	tasks := make([]TaskInfo, 0, len(chats))
	for _, chat := range chats {
		if chat.Name == "" {
			continue
		}
		tasks = append(tasks, TaskInfo{
			ID:           chat.ID,
			Name:         chat.Name,
			Provider:     chat.Provider,
			Workdir:      chat.Workdir,
			StartedAt:    chat.StartedAt,
			UpdatedAt:    chat.UpdatedAt,
			PID:          chat.PID,
			PGID:         chat.PGID,
			Status:       chat.Status,
			Conversation: chat.Conversation,
		})
	}
	return tasks, nil
}
