package claude

// Claude Code lists the tasks it runs in the background in background_tasks_changed
// records: a Bash call with run_in_background, a command it moved to the background
// after its timeout, or a background subagent. Its process runs on for them after its
// result. The input stays open meanwhile, so a message sent then gets its own reply, as
// t3code sends one into its live query, instead of waiting until the tasks end.

// backgroundTaskEntry is one task of a background_tasks_changed list.
type backgroundTaskEntry struct {
	TaskID string `json:"task_id"`
}

// observeBackground keeps the background task list: a
// background_tasks_changed record replaces it, and a task_notification ends
// its task. It reports whether the list changed, and whether the change made
// the turn run on only for background tasks after its result: a task that
// starts after the result, while the input stays open for another reason,
// keeps it open with no result to come.
func (r *Runtime) observeBackground(subtype, taskID string, tasks []backgroundTaskEntry) (changed, becameBackgroundOnly bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	before := r.backgroundOnlyLocked()
	changed = r.updateBackgroundLocked(subtype, taskID, tasks)
	return changed, changed && !before && r.backgroundOnlyLocked()
}

// updateBackgroundLocked applies a record to the background task list. The
// caller holds r.mu.
func (r *Runtime) updateBackgroundLocked(subtype, taskID string, tasks []backgroundTaskEntry) bool {
	switch subtype {
	case "background_tasks_changed":
		running := make(map[string]struct{}, len(tasks))
		for _, task := range tasks {
			if task.TaskID != "" {
				running[task.TaskID] = struct{}{}
			}
		}
		r.background = running
		return true
	case "task_notification":
		if _, ok := r.background[taskID]; !ok {
			return false
		}
		delete(r.background, taskID)
		return true
	default:
		return false
	}
}

// backgroundOnlyLocked reports that Claude Code answered every message it
// was sent and runs on only for its background tasks. The caller holds r.mu.
func (r *Runtime) backgroundOnlyLocked() bool {
	return r.ready && !r.closed && r.settled && r.active == 0 && len(r.queued) == 0 && len(r.steers) == 0 &&
		len(r.background) > 0
}

// BackgroundOnly reports that Claude Code ended its reply and runs on only
// for its background tasks, with its input open for a steered message.
func (r *Runtime) BackgroundOnly() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.backgroundOnlyLocked()
}
