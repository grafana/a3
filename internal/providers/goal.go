package providers

import "errors"

// ErrNativeGoalsUnsupported reports a provider or runtime without the requested
// native goal operation. Callers may use errors.Is across provider boundaries.
var ErrNativeGoalsUnsupported = errors.New("native goal operation is not supported")

// Goal is a snapshot of a provider's native goal. Unknown statuses are retained.
type Goal struct {
	Objective       string
	Status          string
	TokensUsed      int64
	TokenBudget     *int64
	TimeUsedSeconds int64
	Checks          int
	LastCheck       string
}

// GoalUpdate distinguishes no update from a cleared goal.
type GoalUpdate struct{ Goal *Goal }

// GoalAction is a native goal lifecycle request.
type GoalAction struct {
	Kind      string
	Objective string
}

// CloneGoal owns mutable budget storage.
func CloneGoal(g *Goal) *Goal {
	if g == nil {
		return nil
	}
	cp := *g
	if g.TokenBudget != nil {
		budget := *g.TokenBudget
		cp.TokenBudget = &budget
	}
	return &cp
}
