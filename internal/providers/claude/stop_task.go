package claude

// StopThread stops one subagent with Claude Code's stop_task control request. The
// subagent's Agent call then returns, and the main agent goes on.

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/grafana/a3/internal/providers"
)

// observeTask keeps the task ID of each running subagent, by its thread ID:
// the tool use ID of the Agent call that started it. Background shell
// commands are tasks too, but not threads.
func (r *Runtime) observeTask(subtype, taskID, toolUseID, taskType string) {
	if taskID == "" || toolUseID == "" || (taskType != "" && taskType != "local_agent" && taskType != "remote_agent") {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	switch subtype {
	case "task_started":
		if r.tasks == nil {
			r.tasks = make(map[string]string)
		}
		r.tasks[toolUseID] = taskID
	case "task_notification":
		delete(r.tasks, toolUseID)
	}
}

// taskThread returns the thread of the subagent whose task ID a permission
// request names as its agent_id. The stream names a subagent's thread by its
// Agent tool call, so a request is matched to it through the task. An ID of
// no known task stays as it is.
func (r *Runtime) taskThread(agentID string) string {
	if agentID == "" {
		return ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for toolUseID, taskID := range r.tasks {
		if taskID == agentID {
			return toolUseID
		}
	}
	return agentID
}

// StopThread asks Claude Code to stop the subagent of thread threadID and
// waits for its answer. It returns providers.ErrThreadNotRunning for a
// thread with no running task.
func (r *Runtime) StopThread(ctx context.Context, threadID string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	r.mu.Lock()
	taskID := r.tasks[threadID]
	if taskID == "" || r.closed {
		r.mu.Unlock()
		return providers.ErrThreadNotRunning
	}
	r.stopCount++
	requestID := "a3-stop-task-" + strconv.Itoa(r.stopCount)
	answer := make(chan error, 1)
	if r.stops == nil {
		r.stops = make(map[string]chan error)
	}
	r.stops[requestID] = answer
	r.mu.Unlock()

	err := r.writeJSON(map[string]any{
		"type":       "control_request",
		"request_id": requestID,
		"request":    map[string]any{"subtype": "stop_task", "task_id": taskID},
	})
	if err != nil {
		r.dropStop(requestID)
		return fmt.Errorf("write Claude stop_task: %w", err)
	}
	select {
	case err := <-answer:
		return err
	case <-ctx.Done():
		r.dropStop(requestID)
		return ctx.Err()
	}
}

// answerStop delivers Claude Code's answer to a stop_task request. It
// reports false for any other response.
func (r *Runtime) answerStop(requestID, subtype, message string) bool {
	r.mu.Lock()
	answer, ok := r.stops[requestID]
	delete(r.stops, requestID)
	r.mu.Unlock()
	if !ok {
		return false
	}
	switch {
	case subtype == "error" && message != "":
		answer <- fmt.Errorf("claude stop_task: %s", message)
	case subtype == "error":
		answer <- errors.New("claude stop_task failed")
	default:
		answer <- nil
	}
	return true
}

func (r *Runtime) dropStop(requestID string) {
	r.mu.Lock()
	delete(r.stops, requestID)
	r.mu.Unlock()
}
