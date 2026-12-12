package pi

// Steering adds a user message to the running turn with a prompt whose
// streamingBehavior is "steer": Pi reads it before its next model call, or starts a new
// run with it when the last run just ended, so the message is never lost.

import (
	"context"
	"errors"
	"fmt"
)

// ErrTurnSettled reports a steer with no running turn: before the first
// prompt, or after the turn settled.
var ErrTurnSettled = errors.New("pi has no running turn")

// Steer adds text to the running turn and waits for Pi's answer. A steer that
// arrives while Start runs startup commands (fork, model, thinking, entries)
// waits until the initial prompt is written, so it neither fails nor overtakes
// the prompt. A refused steer returns its error and leaves the turn running.
func (p *Runtime) Steer(ctx context.Context, text string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	p.mu.Lock()
	for p.start != nil && !p.start.Compact && p.failed == nil && !p.stdinClosed && !p.completed {
		if p.startWait == nil {
			p.startWait = make(chan struct{})
		}
		wait := p.startWait
		p.mu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-wait:
		}
		p.mu.Lock()
	}
	if p.failed != nil {
		err := p.failed
		p.mu.Unlock()
		return err
	}
	// Input closes once the first prompt is sent, so closing alone does not
	// end the turn; a settled turn has no run and no prompt to answer.
	if p.stdinClosed || p.completed || (!p.active && p.pendingPromptResponses == 0) {
		p.mu.Unlock()
		return ErrTurnSettled
	}
	// A compact start does not open a prompt turn to steer.
	if p.start != nil {
		p.mu.Unlock()
		return ErrTurnStarting
	}
	id := p.nextRequestIDLocked()
	p.pendingPromptResponses++
	answer := make(chan error, 1)
	if p.steers == nil {
		p.steers = make(map[string]chan error)
	}
	p.steers[id] = answer
	p.mu.Unlock()

	command := struct {
		ID                string `json:"id"`
		Type              string `json:"type"`
		Message           string `json:"message"`
		StreamingBehavior string `json:"streamingBehavior"`
	}{ID: id, Type: "prompt", Message: text, StreamingBehavior: "steer"}
	if err := p.writeJSON(command); err != nil {
		p.mu.Lock()
		delete(p.steers, id)
		requestState := p.promptAnsweredLocked(false)
		p.mu.Unlock()
		if requestState {
			if stateErr := p.requestState(); stateErr != nil {
				p.fail(fmt.Errorf("request pi rpc state: %w", stateErr))
			}
		}
		return fmt.Errorf("write pi rpc steer: %w", err)
	}
	select {
	case err := <-answer:
		return err
	case <-ctx.Done():
		// Pi still answers the prompt; keep the ID so a refusal does not fail
		// the turn.
		p.mu.Lock()
		if _, ok := p.steers[id]; ok {
			p.steers[id] = nil
		}
		p.mu.Unlock()
		return ctx.Err()
	}
}

// answerSteer delivers Pi's answer to a steer. It reports false for any other
// response.
func (p *Runtime) answerSteer(id string, success bool, errorMessage string) bool {
	p.mu.Lock()
	answer, ok := p.steers[id]
	delete(p.steers, id)
	p.mu.Unlock()
	if !ok {
		return false
	}
	if answer != nil {
		if success {
			answer <- nil
		} else {
			answer <- fmt.Errorf("pi rpc steer: %s", errorMessage)
		}
	}
	return true
}

// wakeStartWaitersLocked wakes steers waiting for Start to write the prompt.
// The caller holds p.mu.
func (p *Runtime) wakeStartWaitersLocked() {
	if p.startWait != nil {
		close(p.startWait)
		p.startWait = nil
	}
}

// endSteersLocked answers the steers still waiting when the runtime fails.
func (p *Runtime) endSteersLocked(err error) {
	p.wakeStartWaitersLocked()
	for id, answer := range p.steers {
		if answer != nil {
			answer <- err
		}
		delete(p.steers, id)
	}
}
