package codexapp

// StopThread interrupts one subagent's turn with turn/interrupt on the subagent's own
// thread. The root turn goes on: the agent that waits for the subagent gets its
// interrupted state.

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/grafana/a3/internal/providers"
)

// observeChildTurn keeps the running turn of each child thread, from
// turn/started and turn/completed. It reports false for the root thread.
func (r *Runtime) observeChildTurn(method string, params json.RawMessage) bool {
	var event struct {
		ThreadID string `json:"threadId"`
		Turn     struct {
			ID string `json:"id"`
		} `json:"turn"`
	}
	if json.Unmarshal(params, &event) != nil || r.threadID == "" || r.publicThreadID(event.ThreadID) == "" {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case method == "turn/started" && event.Turn.ID != "":
		if r.childTurns == nil {
			r.childTurns = make(map[string]string)
		}
		r.childTurns[event.ThreadID] = event.Turn.ID
	case method == "turn/completed":
		delete(r.childTurns, event.ThreadID)
	}
	return true
}

// StopThread interrupts the running turn of the child thread threadID and
// waits for app-server's answer. It returns providers.ErrThreadNotRunning
// for a thread with no running turn, and ErrTurnSettled after the root turn
// ended. A refused interrupt returns its error and leaves the run going.
func (r *Runtime) StopThread(ctx context.Context, threadID string) error {
	r.mu.Lock()
	if r.settled {
		r.mu.Unlock()
		return ErrTurnSettled
	}
	turnID := r.childTurns[threadID]
	if turnID == "" {
		r.mu.Unlock()
		return providers.ErrThreadNotRunning
	}
	r.nextID++
	id := r.nextID
	key := strconv.FormatInt(id, 10)
	answer := make(chan error, 1)
	if r.threadStops == nil {
		r.threadStops = make(map[string]chan error)
	}
	r.threadStops[key] = answer
	r.mu.Unlock()

	if err := r.writeRequest(id, "turn/interrupt", map[string]any{"threadId": threadID, "turnId": turnID}); err != nil {
		r.dropThreadStop(key)
		return fmt.Errorf("write codex turn/interrupt: %w", err)
	}
	select {
	case err := <-answer:
		return err
	case <-ctx.Done():
		r.dropThreadStop(key)
		return ctx.Err()
	}
}

// answerThreadStop delivers app-server's answer to a child's turn/interrupt.
// It reports false for any other message, so a refusal does not fail the
// run.
func (r *Runtime) answerThreadStop(message rpcMessage) bool {
	key := strings.TrimSpace(string(message.ID))
	r.mu.Lock()
	answer, ok := r.threadStops[key]
	delete(r.threadStops, key)
	r.mu.Unlock()
	if !ok {
		return false
	}
	if message.Error != nil {
		answer <- fmt.Errorf("codex turn/interrupt: %s", message.Error.Message)
	} else {
		answer <- nil
	}
	return true
}

func (r *Runtime) dropThreadStop(key string) {
	r.mu.Lock()
	delete(r.threadStops, key)
	r.mu.Unlock()
}

// endThreadStopsLocked answers the stops still waiting when the turn ends.
func (r *Runtime) endThreadStopsLocked() {
	for key, answer := range r.threadStops {
		answer <- ErrTurnSettled
		delete(r.threadStops, key)
	}
}
