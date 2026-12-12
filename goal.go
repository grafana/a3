package a3

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/grafana/a3/internal/providers"
	providerclaude "github.com/grafana/a3/internal/providers/claude"
)

// ErrNativeGoalsUnsupported reports a provider, operation or installed runtime
// without the requested native goal support. No fallback agent loop runs.
var ErrNativeGoalsUnsupported = providers.ErrNativeGoalsUnsupported

// GoalActionKind names a native goal operation.
type GoalActionKind string

const (
	GoalSet    GoalActionKind = "set"
	GoalGet    GoalActionKind = "get"
	GoalPause  GoalActionKind = "pause"
	GoalResume GoalActionKind = "resume"
	GoalClear  GoalActionKind = "clear"
)

// GoalAction requests a native goal operation. Codex supports every kind;
// Claude supports set/get/clear; Antigravity supports set for one turn only.
// Installed runtimes can refuse operations, including when a feature is disabled.
// Objective is required only for set. A set/resume may carry Prompt on Codex;
// Claude and Antigravity generate their own slash-command prompt.
// Get/pause/clear do not send a user turn on Codex.
type GoalAction struct {
	Kind      GoalActionKind
	Objective string
}

// Goal is the latest observed native state. Status may be active, paused,
// blocked, usage_limited, budget_limited or complete; unknown native values are
// preserved. Zero counters and a nil TokenBudget can mean unreported usage.
// Checks and LastCheck describe Claude's native Stop-hook evaluations.
type Goal struct {
	Objective       string
	Status          string
	TokensUsed      int64
	TokenBudget     *int64
	TimeUsedSeconds int64
	Checks          int
	LastCheck       string
}

// GoalEvent reports a native goal change. Nil means cleared. Antigravity's
// turn-scoped goal emits active when its command is sent, then nil at turn end;
// this does not assert persisted goal state or successful goal completion.
type GoalEvent struct{ Goal *Goal }

func (GoalEvent) streamEvent() {}

func cloneGoal(g *Goal) *Goal {
	return (*Goal)(providers.CloneGoal((*providers.Goal)(g)))
}

func (r *Conversation) appendGoal(g *providers.Goal) {
	event := GoalEvent{Goal: cloneGoal((*Goal)(g))}
	r.deliverStreamOperation(func() string {
		r.streamMu.Lock()
		defer r.streamMu.Unlock()
		if !r.streamClosed {
			r.appendStreamLocked(event)
		}
		return ""
	})
}

// ControlGoal runs a live native goal operation on Codex and waits for its
// acknowledgement. It returns the acknowledged snapshot, or nil when cleared or absent.
// Other providers return ErrNativeGoalsUnsupported; use a new Request with
// Continuation for their supported idle controls. Cancellation stops waiting,
// not a mutation already delivered to the provider. A late native notification
// can still report that mutation. Calls before thread startup or after settlement
// fail; errors remain authoritative regardless of the provider's capabilities.
func (r *Conversation) ControlGoal(ctx context.Context, action GoalAction) (*Goal, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := validateGoalAction(action); err != nil {
		return nil, err
	}
	r.mu.Lock()
	rpc := r.codexRPC
	finished := r.finished || r.stopped
	r.mu.Unlock()
	if rpc == nil {
		return nil, ErrNativeGoalsUnsupported
	}
	if finished {
		return nil, errors.New("a3: conversation has ended")
	}
	goal, err := rpc.ControlGoal(ctx, providers.GoalAction{Kind: string(action.Kind), Objective: strings.TrimSpace(action.Objective)})
	return (*Goal)(goal), err
}

func validateGoalAction(action GoalAction) error {
	switch action.Kind {
	case GoalSet:
		objective := strings.TrimSpace(action.Objective)
		if objective == "" {
			return errors.New("a3: goal objective must not be empty")
		}
		if !utf8.ValidString(objective) || utf8.RuneCountInString(objective) > 4000 {
			return errors.New("a3: goal objective must be valid UTF-8 and at most 4000 characters")
		}
	case GoalGet, GoalPause, GoalResume, GoalClear:
		if action.Objective != "" {
			return errors.New("a3: only goal set accepts an objective")
		}
	default:
		return fmt.Errorf("a3: unknown goal action %q", action.Kind)
	}
	return nil
}

func validateGoals(req Request, native bool) error {
	if req.InitialGoal != nil {
		if !native || req.Provider != Claude || req.Continuation == "" {
			return errors.New("a3: InitialGoal requires a resumed native Claude session")
		}
		if err := validateGoalAction(GoalAction{Kind: GoalSet, Objective: req.InitialGoal.Objective}); err != nil {
			return err
		}
	}
	if req.Goal == nil {
		return nil
	}
	if err := validateGoalAction(*req.Goal); err != nil {
		return err
	}
	if !native {
		return fmt.Errorf("%w: StartCommand", ErrNativeGoalsUnsupported)
	}
	switch req.Provider {
	case Codex:
		if req.Codex.Compact || req.Codex.RevertBeforeTurn != "" {
			return errors.New("a3: goal actions cannot compact or revert a thread")
		}
	case Claude:
		if req.Goal.Kind == GoalPause || req.Goal.Kind == GoalResume {
			return fmt.Errorf("%w: Claude pause/resume", ErrNativeGoalsUnsupported)
		}
	case Antigravity:
		if req.Goal.Kind != GoalSet {
			return fmt.Errorf("%w: Antigravity only supports turn-scoped set", ErrNativeGoalsUnsupported)
		}
	default:
		return fmt.Errorf("%w: provider %q", ErrNativeGoalsUnsupported, req.Provider)
	}
	if req.Goal.Kind != GoalSet && req.Continuation == "" {
		return errors.New("a3: goal control requires Continuation")
	}
	if req.Prompt != "" && (req.Provider != Codex || (req.Goal.Kind != GoalSet && req.Goal.Kind != GoalResume)) {
		return errors.New("a3: goal action conflicts with Prompt")
	}
	if req.Goal.Kind != GoalSet && req.Goal.Kind != GoalResume && (len(req.Images) > 0 || len(req.Attachments) > 0 || req.FollowSubagents) {
		return errors.New("a3: control-only goal action cannot carry turn content")
	}
	return nil
}

func prepareGoalRequest(req Request) Request {
	if req.Goal == nil {
		return req
	}
	switch req.Provider {
	case Claude, Antigravity:
		switch req.Goal.Kind {
		case GoalSet:
			req.Prompt = "/goal " + strings.TrimSpace(req.Goal.Objective)
		case GoalGet:
			req.Prompt = "/goal"
		case GoalClear:
			req.Prompt = "/goal clear"
		}
	case Codex:
		if req.Prompt == "" {
			switch req.Goal.Kind {
			case GoalSet:
				req.Prompt = "The thread goal is already set. Work toward it: " + strings.TrimSpace(req.Goal.Objective)
			case GoalResume:
				req.Prompt = "Continue working toward the thread goal."
			}
		}
	}
	return req
}

func claudeGoalTracker(req Request) *providerclaude.GoalTracker {
	if req.Provider != Claude {
		return nil
	}
	return providerclaude.NewGoalTracker((*providers.Goal)(req.InitialGoal), req.Goal != nil)
}

func nativeGoalAction(action *GoalAction) *providers.GoalAction {
	if action == nil {
		return nil
	}
	return &providers.GoalAction{Kind: string(action.Kind), Objective: strings.TrimSpace(action.Objective)}
}

func antigravityGoalObjective(req Request) string {
	if req.Provider != Antigravity || req.Goal == nil {
		return ""
	}
	return strings.TrimSpace(req.Goal.Objective)
}
