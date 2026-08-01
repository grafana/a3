package a3

import (
	"regexp"
	"testing"
)

func TestIDFormats(t *testing.T) {
	t.Parallel()

	chatIDPattern := regexp.MustCompile(`^a3-chat-\d{8}T\d{6}-[0-9a-f]{12}$`)
	if id := newChatID(); !chatIDPattern.MatchString(id) {
		t.Fatalf("chat ID = %q, want a3-chat-YYYYMMDDTHHMMSS-xxxxxxxxxxxx", id)
	}

	if id := newPoolChatID(42); id != "a3-pool-42" {
		t.Fatalf("pool chat ID = %q, want a3-pool-42", id)
	}

	if id := newPiRPCRequestID(42); id != "a3-rpc-42" {
		t.Fatalf("Pi RPC request ID = %q, want a3-rpc-42", id)
	}
}
