package acp

import (
	"context"
	"errors"
	"fmt"

	acpsdk "github.com/coder/acp-go-sdk"
)

// Steer joins an active OpenCode turn with another session/prompt. The shared
// runtime's other ACP providers continue to send follow-ups sequentially.
func (r *Runtime) Steer(ctx context.Context, text string) error {
	r.mu.Lock()
	for !r.settled && !r.promptSent && (r.promptActive || len(r.queued) > 0) {
		if r.promptReady == nil {
			r.promptReady = make(chan struct{})
		}
		ready := r.promptReady
		r.mu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-r.ctx.Done():
			return r.ctx.Err()
		case <-ready:
		}
		r.mu.Lock()
	}
	if err := ctx.Err(); err != nil {
		r.mu.Unlock()
		return err
	}
	if r.settled || !r.promptSent {
		r.mu.Unlock()
		return errors.New("acp: no active prompt to steer")
	}
	sessionID := r.sessionID
	if r.steers == 0 {
		r.steersDone = make(chan struct{})
	}
	r.steers++
	r.mu.Unlock()

	// The provider may execute the message after its caller stops waiting.
	// Keep it part of the turn until the provider answers or the runtime ends.
	answer := make(chan error, 1)
	go func() {
		response, err := r.conn.Prompt(r.ctx, acpsdk.PromptRequest{
			SessionId: acpsdk.SessionId(sessionID),
			Prompt:    []acpsdk.ContentBlock{acpsdk.TextBlock(text)},
		})
		if err == nil && (response.StopReason == acpsdk.StopReasonRefusal || response.StopReason == acpsdk.StopReasonCancelled) {
			err = fmt.Errorf("acp: steer ended with %s", response.StopReason)
		}
		answer <- err
		r.mu.Lock()
		r.steers--
		if r.steers == 0 {
			close(r.steersDone)
			r.steersDone = nil
		}
		r.mu.Unlock()
	}()
	select {
	case err := <-answer:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}
