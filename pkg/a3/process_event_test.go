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

	states := []ProcessState{
		ProcessStateQueued,
		ProcessStateRunning,
		ProcessStateCompleted,
		ProcessStateFailed,
		ProcessStateStopped,
	}
	wantStates := []ProcessState{"queued", "running", "completed", "failed", "stopped"}
	if !reflect.DeepEqual(states, wantStates) {
		t.Fatalf("states = %#v, want %#v", states, wantStates)
	}

	when := time.Date(2026, time.August, 4, 22, 0, 0, 0, time.UTC)
	var event StreamEvent = ProcessEvent{
		ID:       "a3-process-1",
		Provider: ProviderCodex,
		State:    ProcessStateRunning,
		PID:      43122,
		PGID:     43122,
		ExitCode: -1,
		Time:     when,
	}
	got, ok := event.(ProcessEvent)
	if !ok {
		t.Fatalf("event type = %T, want ProcessEvent", event)
	}
	if got.ID != "a3-process-1" || got.Provider != ProviderCodex || got.State != ProcessStateRunning {
		t.Fatalf("event identity = %#v", got)
	}
	if got.PID != 43122 || got.PGID != 43122 || got.ExitCode != -1 || got.Time != when {
		t.Fatalf("event process data = %#v", got)
	}
}
