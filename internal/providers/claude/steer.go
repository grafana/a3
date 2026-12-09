package claude

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
)

var (
	// ErrSteerUnsupported reports a Claude Code that does not report the
	// progress of its messages, so a steer could not be followed.
	ErrSteerUnsupported = errors.New("claude code does not report message progress")
	// ErrTurnNotStarted reports a steer before the first prompt was sent.
	ErrTurnNotStarted = errors.New("claude turn has not started")
	// ErrTurnSettled reports a steer after the turn ended.
	ErrTurnSettled = errors.New("claude turn already ended")
	// ErrSteerDropped reports a steer that Claude Code dropped before it read it.
	ErrSteerDropped = errors.New("claude code dropped the message")
)

// steer is a steered message that Claude Code has not answered yet. ack
// receives Claude Code's first answer: nil once it queued or started the
// message, or the reason it dropped it. dropped, when set, hears that Claude
// Code dropped the message after it took it. started records that Claude Code
// added the message to the conversation, so a stop before its reply ends
// loses nothing.
type steer struct {
	ack     chan error
	acked   bool
	started bool
	dropped func()
}

// Steer adds text to the running turn and waits until Claude Code takes or
// drops it. A dropped steer returns ErrSteerDropped and leaves the turn
// running. Claude Code can still drop a message after it queued it, or stop
// before reading it. In that case the runtime calls dropped once, if supplied.
func (r *Runtime) Steer(ctx context.Context, text string, dropped func()) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	id := newMessageUUID()
	r.mu.Lock()
	switch {
	case !r.ready:
		r.mu.Unlock()
		return ErrTurnNotStarted
	case r.closed || (r.settled && r.active == 0 && len(r.steers) == 0):
		r.mu.Unlock()
		return ErrTurnSettled
	case !r.reportsProgress:
		r.mu.Unlock()
		return ErrSteerUnsupported
	}
	pending := &steer{ack: make(chan error, 1), dropped: dropped}
	if r.steers == nil {
		r.steers = make(map[string]*steer)
	}
	r.steers[id] = pending
	r.mu.Unlock()

	message := userMessage(text)
	message["uuid"] = id
	// "next" reads the message after the running tool calls; "now" would
	// cancel them.
	message["priority"] = "next"
	if err := r.writeJSON(message); err != nil {
		r.mu.Lock()
		delete(r.steers, id)
		r.mu.Unlock()
		if closeErr := r.closeIfIdle(); closeErr != nil {
			r.callbacks.Error(fmt.Errorf("close Claude input: %w", closeErr))
		}
		return fmt.Errorf("write claude steer: %w", err)
	}
	select {
	case err := <-pending.ack:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// observePrompts records that Claude Code reports the progress of messages,
// and settles the steers that a result answered or a lifecycle record ended.
func (r *Runtime) observePrompts(recordType, commandUUID, state string, answered []string) {
	var lost []func()
	r.mu.Lock()
	if recordType == "command_lifecycle" || len(answered) > 0 {
		r.reportsProgress = true
	}
	if recordType == "result" {
		for _, id := range answered {
			r.endSteerLocked(id, nil)
		}
	}
	if recordType == "command_lifecycle" {
		if pending := r.steers[commandUUID]; pending != nil {
			switch state {
			case "queued":
				r.ackSteerLocked(pending, nil)
			case "started":
				pending.started = true
				r.ackSteerLocked(pending, nil)
			case "completed":
				// Claude Code also completes a message it never started, which
				// the model then did not read.
				if pending.started {
					r.endSteerLocked(commandUUID, nil)
					break
				}
				lost = append(lost, takenSteer(pending)...)
				r.endSteerLocked(commandUUID, ErrSteerDropped)
			case "cancelled", "discarded", "refused":
				lost = append(lost, takenSteer(pending)...)
				r.endSteerLocked(commandUUID, ErrSteerDropped)
			}
		}
	}
	r.mu.Unlock()
	for _, dropped := range lost {
		dropped()
	}
}

func (r *Runtime) ackSteerLocked(pending *steer, err error) {
	if pending.acked {
		return
	}
	pending.acked = true
	pending.ack <- err
}

func (r *Runtime) endSteerLocked(id string, err error) {
	pending := r.steers[id]
	if pending == nil {
		return
	}
	delete(r.steers, id)
	r.ackSteerLocked(pending, err)
}

// takenSteer is the dropped function of a steer that Claude Code took but has
// not read yet, which a drop now loses. A started steer loses nothing: the
// model read the message, so sending it again would deliver it twice.
func takenSteer(pending *steer) []func() {
	if pending.acked && !pending.started && pending.dropped != nil {
		return []func(){pending.dropped}
	}
	return nil
}

// DropUnansweredSteers ends the steers that Claude Code never answered, as
// when its process ended first, and calls the dropped function of each one it
// had taken.
func (r *Runtime) DropUnansweredSteers() {
	r.mu.Lock()
	var lost []func()
	for id, pending := range r.steers {
		lost = append(lost, takenSteer(pending)...)
		r.endSteerLocked(id, ErrTurnSettled)
	}
	r.mu.Unlock()
	for _, dropped := range lost {
		dropped()
	}
}

// endSteersLocked answers every steer still waiting when the turn stops, and
// returns the dropped function of each one Claude Code had taken, for the
// caller to call once it no longer holds r.mu.
func (r *Runtime) endSteersLocked(err error) []func() {
	var lost []func()
	for id, pending := range r.steers {
		lost = append(lost, takenSteer(pending)...)
		r.endSteerLocked(id, err)
	}
	return lost
}

// newMessageUUID returns a random version 4 UUID for a user message.
func newMessageUUID() string {
	var b [16]byte
	rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
