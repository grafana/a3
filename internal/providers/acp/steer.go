package acp

import (
	"context"
	"errors"
	"time"

	acpsdk "github.com/coder/acp-go-sdk"
)

// ErrTurnSettled reports a steer with no active prompt turn to join.
var ErrTurnSettled = errors.New("acp turn already ended")

// Steer sends text as another session/prompt while the active prompt turn
// runs, for an agent that adds it to that turn, as OpenCode does: OpenCode
// reads the new message at its next step and answers both prompts when the
// turn ends. Steer returns once the prompt is on its way; the run settles
// after the agent answered it, so a steer that reached the agent just after
// the turn ended still gets its own reply. A steer that comes while the
// session starts, before the turn's prompt reached the agent, waits for it,
// so that it cannot overtake the prompt.
func (r *Runtime) Steer(ctx context.Context, text string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	r.mu.Lock()
	for !r.settled && !r.promptSent && (r.promptActive || len(r.queued) > 0) {
		if r.sentWait == nil {
			r.sentWait = make(chan struct{})
		}
		sent := r.sentWait
		r.mu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-r.ctx.Done():
			return ErrTurnSettled
		case <-sent:
		}
		r.mu.Lock()
	}
	if r.settled || !r.promptActive || !r.promptSent || r.sessionID == "" {
		r.mu.Unlock()
		return ErrTurnSettled
	}
	sessionID := r.sessionID
	r.steers++
	r.lastProgress = time.Now()
	select {
	case r.steerStart <- struct{}{}:
	default:
	}
	r.mu.Unlock()
	go func() {
		// The answer comes when the turn ends; the turn's own prompt reports
		// how it ended.
		_, _ = r.conn.Prompt(r.ctx, acpsdk.PromptRequest{
			SessionId: acpsdk.SessionId(sessionID),
			Prompt:    []acpsdk.ContentBlock{acpsdk.TextBlock(text)},
		})
		r.mu.Lock()
		r.steers--
		r.mu.Unlock()
		select {
		case r.steerDone <- struct{}{}:
		default:
		}
	}()
	return nil
}

// releaseSteerWaitLocked wakes the steers that wait for the prompt to reach
// the agent. The caller holds r.mu.
func (r *Runtime) releaseSteerWaitLocked() {
	if r.sentWait != nil {
		close(r.sentWait)
		r.sentWait = nil
	}
}

// PromptRunning reports that the agent works on a prompt that it has not
// answered yet.
func (r *Runtime) PromptRunning() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return !r.settled && r.promptActive && r.promptSent && r.sessionID != ""
}

// BackgroundOnly reports that the agent ended its reply and the run stays open
// only for detached background work (HoldAfterPrompt) with no active steer.
func (r *Runtime) BackgroundOnly() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.isBackgroundOnlyLocked()
}

func (r *Runtime) isBackgroundOnlyLocked() bool {
	return !r.settled && r.holdingAfterPrompt && r.steers == 0 && len(r.queued) == 0 && r.unanswered == 0
}

func (r *Runtime) awaitingSteers() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.steers > 0
}

// awaitSteers waits until the agent answered every steer, or the run ends.
func (r *Runtime) awaitSteers() {
	for r.awaitingSteers() {
		select {
		case <-r.ctx.Done():
			return
		case <-r.steerDone:
		}
	}
}
