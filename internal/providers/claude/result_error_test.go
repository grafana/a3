package claude

import (
	"testing"
)

func TestAFailedResultSaysWhyFromItsErrors(t *testing.T) {
	event := Parse(`{"type":"result","subtype":"error_during_execution","is_error":true,"session_id":"s1","errors":["No conversation found with session ID: s1"]}`)
	if event.Err == nil || event.Err.Error() != "claude result failed: No conversation found with session ID: s1" {
		t.Fatalf("got %v", event.Err)
	}
	plain := Parse(`{"type":"result","subtype":"error_during_execution","is_error":true,"session_id":"s1"}`)
	if plain.Err == nil || plain.Err.Error() != "claude result failed: error_during_execution" {
		t.Fatalf("got %v", plain.Err)
	}
}
