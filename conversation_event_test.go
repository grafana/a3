// Test overview:
//
// System under test: the public provider-neutral process lifecycle event contract.
// These tests protect the stable state values and closed StreamEvent integration.

package a3

import (
	"reflect"
	"testing"
	"time"
)

func TestProcessEventContract(t *testing.T) {
	t.Parallel()

	states := []ConversationState{
		ConversationStateRunning,
		ConversationStateCompleted,
		ConversationStateFailed,
		ConversationStateStopped,
	}
	wantStates := []ConversationState{"running", "completed", "failed", "stopped"}
	if !reflect.DeepEqual(states, wantStates) {
		t.Fatalf("states = %#v, want %#v", states, wantStates)
	}

	when := time.Date(2026, time.August, 4, 22, 0, 0, 0, time.UTC)
	var event StreamEvent = ConversationEvent{
		ID:       "a3-conversation-1",
		Provider: Codex,
		State:    ConversationStateRunning,
		PID:      43122,
		PGID:     43122,
		ExitCode: -1,
		Time:     when,
	}
	got, ok := event.(ConversationEvent)
	if !ok {
		t.Fatalf("event type = %T, want ConversationEvent", event)
	}
	if got.ID != "a3-conversation-1" || got.Provider != Codex || got.State != ConversationStateRunning {
		t.Fatalf("event identity = %#v", got)
	}
	if got.PID != 43122 || got.PGID != 43122 || got.ExitCode != -1 || got.Time != when {
		t.Fatalf("event process data = %#v", got)
	}
}
