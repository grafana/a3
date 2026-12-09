package codexapp

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// ErrTurnSettled reports a steer that came after the turn ended.
var ErrTurnSettled = errors.New("codex turn already ended")

// ErrTurnNotStarted reports a steer before app-server named the turn.
var ErrTurnNotStarted = errors.New("codex turn has not started")

// Steer adds text to the active turn and waits for app-server's answer. A
// refused steer, such as one that races the end of the turn, returns its
// error and leaves the turn running.
func (r *Runtime) Steer(ctx context.Context, text string) error {
	r.mu.Lock()
	if r.settled {
		r.mu.Unlock()
		return ErrTurnSettled
	}
	if r.threadID == "" || r.turnID == "" {
		r.mu.Unlock()
		return ErrTurnNotStarted
	}
	r.nextID++
	id := r.nextID
	key := strconv.FormatInt(id, 10)
	answer := make(chan error, 1)
	if r.steers == nil {
		r.steers = make(map[string]chan error)
	}
	r.steers[key] = answer
	params := map[string]any{
		"threadId":       r.threadID,
		"expectedTurnId": r.turnID,
		"input":          []map[string]any{{"type": "text", "text": text}},
	}
	r.mu.Unlock()

	if err := r.writeRequest(id, "turn/steer", params); err != nil {
		r.dropSteer(key)
		return fmt.Errorf("write codex turn/steer: %w", err)
	}
	select {
	case err := <-answer:
		return err
	case <-ctx.Done():
		return ctx.Err() // Keep the request registered to consume a late refusal.
	}
}

// answerSteer delivers app-server's answer to a turn/steer request. It
// reports false for any other message.
func (r *Runtime) answerSteer(message rpcMessage) bool {
	key := strings.TrimSpace(string(message.ID))
	r.mu.Lock()
	answer, ok := r.steers[key]
	delete(r.steers, key)
	r.mu.Unlock()
	if !ok {
		return false
	}
	if answer == nil {
		return true // The turn settled before this response arrived.
	}
	if message.Error != nil {
		answer <- fmt.Errorf("codex turn/steer: %s", message.Error.Message)
	} else {
		answer <- nil
	}
	return true
}

func (r *Runtime) dropSteer(key string) {
	r.mu.Lock()
	delete(r.steers, key)
	r.mu.Unlock()
}

// endSteers answers the steers still waiting when the turn ends.
func (r *Runtime) endSteersLocked() {
	for key, answer := range r.steers {
		answer <- ErrTurnSettled
		r.steers[key] = nil
	}
}
