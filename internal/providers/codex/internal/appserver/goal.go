package codexapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/grafana/a3/internal/providers"
)

const goalContinuationGrace = 5 * time.Second
const goalPauseGrace = 2 * time.Second

type goalReply struct {
	goal *providers.Goal
	err  error
}
type pendingGoalRequest struct {
	method string
	stage  string // empty for live RPCs; otherwise a startup or shutdown step
	answer chan goalReply
}

type wireGoal struct {
	ThreadID        string `json:"threadId"`
	Objective       string `json:"objective"`
	Status          string `json:"status"`
	TokensUsed      int64  `json:"tokensUsed"`
	TokenBudget     *int64 `json:"tokenBudget"`
	TimeUsedSeconds int64  `json:"timeUsedSeconds"`
}

func decodeGoal(raw json.RawMessage, threadID string) (*providers.Goal, error) {
	if len(raw) == 0 {
		return nil, errors.New("missing goal in native response")
	}
	if string(raw) == "null" {
		return nil, nil
	}
	var goal wireGoal
	if err := json.Unmarshal(raw, &goal); err != nil {
		return nil, fmt.Errorf("decode native goal: %w", err)
	}
	if strings.TrimSpace(goal.Objective) == "" || goal.Status == "" {
		return nil, errors.New("native goal is missing objective or status")
	}
	if goal.ThreadID != "" && goal.ThreadID != threadID {
		return nil, errors.New("native goal belongs to another thread")
	}
	switch goal.Status {
	case "usageLimited":
		goal.Status = "usage_limited"
	case "budgetLimited":
		goal.Status = "budget_limited"
	}
	if goal.TokenBudget != nil {
		budget := max(int64(0), *goal.TokenBudget)
		goal.TokenBudget = &budget
	}
	return &providers.Goal{Objective: strings.TrimSpace(goal.Objective), Status: goal.Status, TokensUsed: max(int64(0), goal.TokensUsed), TokenBudget: goal.TokenBudget, TimeUsedSeconds: max(int64(0), goal.TimeUsedSeconds)}, nil
}

func goalParams(action providers.GoalAction) (string, map[string]any, error) {
	params := map[string]any{}
	switch action.Kind {
	case "set":
		if strings.TrimSpace(action.Objective) == "" {
			return "", nil, errors.New("goal objective must not be empty")
		}
		params["objective"] = strings.TrimSpace(action.Objective)
		params["status"] = "active"
		return "thread/goal/set", params, nil
	case "pause":
		params["status"] = "paused"
		return "thread/goal/set", params, nil
	case "resume":
		params["status"] = "active"
		return "thread/goal/set", params, nil
	case "get":
		return "thread/goal/get", params, nil
	case "clear":
		return "thread/goal/clear", params, nil
	default:
		return "", nil, fmt.Errorf("unknown goal action %q", action.Kind)
	}
}

// ControlGoal waits only for the native RPC. It never starts a turn or a loop.
func (r *Runtime) ControlGoal(ctx context.Context, action providers.GoalAction) (*providers.Goal, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	method, params, err := goalParams(action)
	if err != nil {
		return nil, err
	}
	answer := make(chan goalReply, 1)
	key, err := r.sendGoalRequest(method, params, "", answer)
	if err != nil {
		return nil, err
	}
	select {
	case reply := <-answer:
		return reply.goal, reply.err
	case <-ctx.Done():
		// Keep a tombstone: a late refused goal request must not fail the turn.
		r.mu.Lock()
		if pending, ok := r.goalRequests[key]; ok {
			pending.answer = nil
			r.goalRequests[key] = pending
		}
		r.mu.Unlock()
		return nil, ctx.Err()
	}
}

func (r *Runtime) sendGoalRequest(method string, params map[string]any, stage string, answer chan goalReply) (string, error) {
	r.mu.Lock()
	if r.settled || r.goalEnded {
		r.mu.Unlock()
		return "", ErrTurnSettled
	}
	if r.threadID == "" {
		r.mu.Unlock()
		return "", ErrTurnNotStarted
	}
	params["threadId"] = r.threadID
	r.nextID++
	id := r.nextID
	key := strconv.FormatInt(id, 10)
	if r.goalRequests == nil {
		r.goalRequests = make(map[string]pendingGoalRequest)
	}
	r.goalRequests[key] = pendingGoalRequest{method: method, stage: stage, answer: answer}
	r.mu.Unlock()
	if err := r.writeRequest(id, method, params); err != nil {
		r.mu.Lock()
		delete(r.goalRequests, key)
		r.mu.Unlock()
		return "", fmt.Errorf("write codex %s: %w", method, err)
	}
	return key, nil
}

func (r *Runtime) goalStep(stage, method string, params map[string]any) {
	if _, err := r.sendGoalRequest(method, params, stage, nil); err != nil {
		r.fail(err)
	}
}

func (r *Runtime) answerGoalRequest(message rpcMessage) bool {
	key := strings.TrimSpace(string(message.ID))
	r.mu.Lock()
	pending, ok := r.goalRequests[key]
	delete(r.goalRequests, key)
	settled := r.settled || r.goalEnded
	threadID := r.threadID
	r.mu.Unlock()
	if !ok {
		return false
	}
	if settled {
		return true
	}
	var reply goalReply
	if message.Error != nil {
		if message.Error.Code == -32601 || (message.Error.Code == -32600 && (strings.Contains(message.Error.Message, "goals feature is disabled") || strings.HasPrefix(message.Error.Message, "Invalid request: unknown variant"))) {
			reply.err = fmt.Errorf("%w: %s", providers.ErrNativeGoalsUnsupported, message.Error.Message)
		} else {
			reply.err = fmt.Errorf("codex %s: %s", pending.method, message.Error.Message)
		}
	} else if pending.method != "thread/goal/clear" {
		var result struct {
			Goal json.RawMessage `json:"goal"`
		}
		if err := json.Unmarshal(message.Result, &result); err != nil {
			reply.err = fmt.Errorf("decode codex %s: %w", pending.method, err)
		} else {
			reply.goal, reply.err = decodeGoal(result.Goal, threadID)
		}
		if reply.err == nil && reply.goal == nil && pending.method == "thread/goal/set" {
			reply.err = errors.New("codex goal/set returned no goal")
		}
	}
	if reply.err == nil {
		r.recordGoal(reply.goal)
	}
	if pending.answer != nil {
		pending.answer <- goalReply{goal: providers.CloneGoal(reply.goal), err: reply.err}
	}
	if pending.stage == "" {
		return true
	}
	if reply.err != nil {
		r.fail(reply.err)
		return true
	}
	switch pending.stage {
	case "clear-before-set":
		r.stageGoalSet()
	case "set-paused":
		r.mu.Lock()
		r.goalActivate = true
		thread := r.goalThread
		interrupted := r.goalInterrupted
		r.mu.Unlock()
		if interrupted {
			r.complete("stopped", nil)
		} else {
			r.startPromptTurn(thread)
		}
	case "activate":
		r.mu.Lock()
		r.goalActivating = false
		if r.goalActivationDone != nil {
			close(r.goalActivationDone)
			r.goalActivationDone = nil
		}
		interrupted := r.goalInterrupted
		r.mu.Unlock()
		if interrupted {
			r.goalStep("interrupt-pause", "thread/goal/set", map[string]any{"status": "paused"})
		}
	case "expire-pause":
		r.complete("completed", nil)
	case "interrupt-pause":
		r.mu.Lock()
		held := r.goalHeld
		r.mu.Unlock()
		if held {
			r.complete("stopped", nil)
		}
	default:
		r.complete("completed", nil) // get, pause and clear are control-only
	}
	return true
}

func (r *Runtime) startGoalAction(thread threadResponse) {
	r.mu.Lock()
	r.goalThread = thread
	r.mu.Unlock()
	switch r.config.Goal.Kind {
	case "set":
		if r.config.Conversation != "" {
			r.goalStep("clear-before-set", "thread/goal/clear", map[string]any{})
		} else {
			r.stageGoalSet()
		}
	case "resume":
		r.mu.Lock()
		r.goalActivate = true
		r.mu.Unlock()
		r.startPromptTurn(thread)
	default:
		method, params, err := goalParams(*r.config.Goal)
		if err != nil {
			r.fail(err)
			return
		}
		r.goalStep(r.config.Goal.Kind, method, params)
	}
}

func (r *Runtime) stageGoalSet() {
	r.goalStep("set-paused", "thread/goal/set", map[string]any{"objective": r.config.Goal.Objective, "status": "paused"})
}

func (r *Runtime) activateGoal() {
	r.mu.Lock()
	activate := r.goalActivate && !r.goalInterrupted && !r.settled
	r.goalActivate = false
	r.goalActivating = activate
	if activate {
		r.goalActivationDone = make(chan struct{})
	}
	r.mu.Unlock()
	if activate {
		r.goalStep("activate", "thread/goal/set", map[string]any{"status": "active"})
	}
}

func (r *Runtime) recordGoal(goal *providers.Goal) {
	// Serialize updates from transcript capture and live controls so subscribers
	// receive owned snapshots in the same order as the runtime's state changes.
	r.goalEmitMu.Lock()
	r.mu.Lock()
	if r.settled || r.goalEnded {
		r.mu.Unlock()
		r.goalEmitMu.Unlock()
		return
	}
	r.goal = providers.CloneGoal(goal)
	release := r.goalHeld && (goal == nil || goal.Status != "active") && !r.goalInterrupted
	r.mu.Unlock()
	if r.callbacks.Goal != nil {
		r.callbacks.Goal(providers.CloneGoal(goal))
	}
	r.goalEmitMu.Unlock()
	if release {
		r.complete("completed", nil)
	}
}

func (r *Runtime) handleGoalNotification(method string, params json.RawMessage) {
	var notification struct {
		ThreadID string          `json:"threadId"`
		Goal     json.RawMessage `json:"goal"`
	}
	if err := json.Unmarshal(params, &notification); err != nil {
		r.fail(fmt.Errorf("decode codex %s: %w", method, err))
		return
	}
	r.mu.Lock()
	threadID := r.threadID
	r.mu.Unlock()
	if threadID == "" || notification.ThreadID != threadID {
		return
	}
	if method == "thread/goal/cleared" {
		r.recordGoal(nil)
		return
	}
	goal, err := decodeGoal(notification.Goal, threadID)
	if err != nil {
		r.fail(err)
		return
	}
	r.recordGoal(goal)
}

func (r *Runtime) controlOnlyGoal() bool {
	return r.config.Goal != nil && r.config.Goal.Kind != "set" && r.config.Goal.Kind != "resume"
}

func (r *Runtime) holdGoalTurn() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.settled || r.goalInterrupted || (r.goal == nil || r.goal.Status != "active") && !r.goalActivate && !r.goalActivating {
		return false
	}
	r.goalHeld = true
	r.turnID = ""
	r.goalGeneration++
	gen := r.goalGeneration
	if r.goalTimer != nil {
		r.goalTimer.Stop()
	}
	r.goalTimer = time.AfterFunc(goalContinuationGrace, func() { r.expireGoalTurn(gen) })
	return true
}

func (r *Runtime) adoptGoalTurn(params json.RawMessage) {
	var event struct {
		ThreadID string `json:"threadId"`
		Turn     struct {
			ID string `json:"id"`
		} `json:"turn"`
	}
	if json.Unmarshal(params, &event) != nil || event.Turn.ID == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.settled || !r.goalHeld || event.ThreadID != r.threadID {
		return
	}
	if r.goalTimer != nil {
		r.goalTimer.Stop()
		r.goalTimer = nil
	}
	r.goalGeneration++
	r.goalHeld = false
	r.turnID = event.Turn.ID
	r.wakeSteersLocked()
}

func (r *Runtime) expireGoalTurn(gen uint64) {
	r.mu.Lock()
	if r.settled || !r.goalHeld || gen != r.goalGeneration {
		r.mu.Unlock()
		return
	}
	if r.goalTimer != nil {
		r.goalTimer.Stop()
	}
	// Stop accepting new continuation turns while the native pause is pending.
	r.goalHeld = false
	// A bounded timeout fails honestly if the pause is not acknowledged.
	r.goalTimer = time.AfterFunc(goalPauseGrace, func() {
		r.complete("failed", errors.New("codex native goal pause was not acknowledged before continuation timeout"))
	})
	r.mu.Unlock()
	r.goalStep("expire-pause", "thread/goal/set", map[string]any{"status": "paused"})
}

func (r *Runtime) interruptGoal() error {
	r.mu.Lock()
	active := !r.settled && r.goal != nil && r.goal.Status == "active"
	r.goalInterrupted = true
	r.mu.Unlock()
	if active {
		_, err := r.sendGoalRequest("thread/goal/set", map[string]any{"status": "paused"}, "interrupt-pause", nil)
		return err
	}
	return nil
}

func (r *Runtime) pauseActiveGoal(ctx context.Context) error {
	r.mu.Lock()
	r.goalInterrupted = true
	// Stop owns the pause now. Keep the hold open to adopt a continuation
	// for the interrupt while waiting for the pause acknowledgement.
	if r.goalHeld && r.goalTimer != nil {
		r.goalTimer.Stop()
		r.goalTimer = nil
		r.goalGeneration++
	}
	activation := r.goalActivationDone
	r.mu.Unlock()
	if activation != nil {
		select {
		case <-activation:
		case <-ctx.Done():
			return fmt.Errorf("wait for codex goal activation before pause: %w", ctx.Err())
		}
	}
	r.mu.Lock()
	active := !r.settled && r.goal != nil && r.goal.Status == "active"
	r.mu.Unlock()
	if !active {
		return nil
	}
	_, err := r.ControlGoal(ctx, providers.GoalAction{Kind: "pause"})
	return err
}

// EndGoals stops timers and releases live waiters after process exit. The normal
// turn completion path also calls endGoalsLocked before invoking callbacks.
func (r *Runtime) EndGoals() { r.mu.Lock(); r.endGoalsLocked(); r.mu.Unlock() }
func (r *Runtime) endGoalsLocked() {
	r.goalEnded = true
	if r.goalActivationDone != nil {
		close(r.goalActivationDone)
		r.goalActivationDone = nil
	}
	if r.goalTimer != nil {
		r.goalTimer.Stop()
		r.goalTimer = nil
	}
	r.goalHeld = false
	r.goalGeneration++
	for key, pending := range r.goalRequests {
		if pending.answer != nil {
			pending.answer <- goalReply{err: ErrTurnSettled}
			pending.answer = nil
			r.goalRequests[key] = pending
		}
	}
}
