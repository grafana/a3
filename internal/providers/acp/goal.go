package acp

import (
	"fmt"

	"github.com/grafana/a3/internal/providers"
)

// beginGoalPrompt projects the lifetime of Antigravity's advertised native
// slash command, not a persistent goal protocol. Refuse before sending a prompt
// when the session did not advertise the command.
func (r *Runtime) beginGoalPrompt(sessionID string) (bool, error) {
	r.goalEventsMu.Lock()
	defer r.goalEventsMu.Unlock()
	r.mu.Lock()
	if r.settled {
		r.mu.Unlock()
		return false, nil
	}
	if !r.goalCommandOffered || r.goalCommandSession != sessionID {
		r.mu.Unlock()
		return false, fmt.Errorf("%w: %s session does not advertise /goal", providers.ErrNativeGoalsUnsupported, r.config.Agent)
	}
	r.goalRunning = true
	r.mu.Unlock()
	if r.callbacks.Goal != nil {
		r.callbacks.Goal(&providers.Goal{Objective: r.config.GoalObjective, Status: "active"})
	}
	return true, nil
}

func (r *Runtime) endGoalPrompt() {
	r.goalEventsMu.Lock()
	defer r.goalEventsMu.Unlock()
	r.mu.Lock()
	running := r.goalRunning
	r.goalRunning = false
	r.mu.Unlock()
	if running && r.callbacks.Goal != nil {
		r.callbacks.Goal(nil)
	}
}
