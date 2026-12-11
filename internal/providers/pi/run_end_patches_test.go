// Tests for the Grafana-local patch that ends a turn on Pi 0.76's agent_end.

package pi

import "testing"

// Pi 0.76.0 ends a run with agent_end and sends no agent_settled.
func TestAgentEndSettlesTheTurn(t *testing.T) {
	runtime, input, failed := runningTurn(t)
	runtime.HandleLine(`{"type":"agent_end","messages":[],"willRetry":false}`)
	state := input.next(t)
	if state.Type != "get_state" {
		t.Fatalf("command = %+v, want get_state", state)
	}
	runtime.HandleLine(`{"type":"response","id":"` + state.ID + `","command":"get_state","success":true,"data":{"sessionId":"s1"}}`)
	if !runtime.Completed() {
		t.Fatal("the turn did not complete after agent_end")
	}
	if errs := failed.list(); len(errs) != 0 {
		t.Fatalf("the turn failed: %v", errs)
	}
}

// A run that Pi retries, or a compaction after it, keeps the turn open until
// it ends.
func TestTurnWaitsForARetryAndACompaction(t *testing.T) {
	runtime, input, _ := runningTurn(t)
	runtime.HandleLine(`{"type":"agent_end","messages":[],"willRetry":true}`)
	runtime.HandleLine(`{"type":"agent_end","messages":[],"willRetry":false}`)
	state := input.next(t)
	runtime.HandleLine(`{"type":"response","id":"` + state.ID + `","command":"get_state","success":true,"data":{"sessionId":"s1","isCompacting":true}}`)
	if runtime.Completed() {
		t.Fatal("the turn completed while Pi compacted")
	}
	runtime.HandleLine(`{"type":"compaction_end"}`)
	state = input.next(t)
	if state.Type != "get_state" {
		t.Fatalf("command = %+v, want get_state after the compaction", state)
	}
	runtime.HandleLine(`{"type":"response","id":"` + state.ID + `","command":"get_state","success":true,"data":{"sessionId":"s1"}}`)
	if !runtime.Completed() {
		t.Fatal("the turn did not complete after the compaction")
	}
}
